package rfq

import (
	"context"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/erc4626"
	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/lifiroute"
)

type settlementRouting interface {
	Settlement(tokenIn, tokenOut common.Address) (common.Address, bool)
	Quote(ctx context.Context, from, to common.Address, amount *big.Int, maxSlippage *int64) (lifiroute.Quote, error)
}

func settlementToken(routing settlementRouting, in, out common.Address) (common.Address, bool) {
	if routing != nil {
		if settlement, composed := routing.Settlement(in, out); composed {
			return settlement, true
		}
	}
	return out, false
}

var approvalBinding = erc4626.NewIERC4626()

func conversionCalls(settlement common.Address, amount *big.Int, route lifiroute.Quote) []executorCall {
	zero := new(big.Int)
	reset := executorCall{Target: settlement, Value: zero, Data: approvalBinding.PackApprove(route.Router, zero)}
	return []executorCall{
		reset, // Supports ERC-20s that require a zero allowance before setting a new one.
		{Target: settlement, Value: zero, Data: approvalBinding.PackApprove(route.Router, amount)},
		{Target: route.Router, Value: zero, Data: route.Data},
		reset,
	}
}

func (e *executionService) fillConversion(
	ctx context.Context, order executor.IReactorOrder, selected *fillPlan, maxSlippage *int64,
) ([]executorCall, time.Time, error) {
	final := order.Outputs[0].Token // executableOrderTerms already verified the common output token.
	settlement, composed := settlementToken(e.routing, order.Request.TokenIn, final)
	if !composed {
		return nil, time.Time{}, nil
	}
	if selected.TokenOut != settlement || selected.QuotedAmountOut == nil || selected.QuotedAmountOut.Sign() <= 0 {
		return nil, time.Time{}, errors.Errorf("settlement plan token/amount %s/%v differs from %s or is nonpositive",
			selected.TokenOut.Hex(), selected.QuotedAmountOut, settlement.Hex())
	}
	total := new(big.Int)
	for _, leg := range selected.Legs {
		total.Add(total, leg.AmountOut)
	}
	if total.Cmp(selected.QuotedAmountOut) != 0 {
		return nil, time.Time{}, errors.Errorf("settlement leg total %s differs from planned conversion input %s", total, selected.QuotedAmountOut)
	}
	required, err := sumOrderOutputs(order.Outputs)
	if err != nil {
		return nil, time.Time{}, err
	}
	route, err := e.routing.Quote(ctx, settlement, final, total, maxSlippage)
	if err != nil {
		return nil, time.Time{}, err
	}
	if route.Minimum.Cmp(required) < 0 {
		return nil, time.Time{}, errors.Errorf("LI.FI route minimum %s is below required signed %s output %s", route.Minimum, final.Hex(), required)
	}
	return conversionCalls(settlement, total, route), route.ValidUntil, nil
}

func logConversionRetry(ctx context.Context, err error) {
	observability.Decline(ctx, "fill_conversion_unavailable", err.Error())
	observability.Log(ctx).Info("conversion route unavailable; retrying open order", "reason", err.Error())
}
