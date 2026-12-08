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
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/settlementroute"
)

type settlementRouting interface {
	Provider() string
	Settlement(tokenIn, tokenOut common.Address) (common.Address, bool)
	Quotes(ctx context.Context, from, to common.Address, amount *big.Int, terms settlementroute.Terms) ([]settlementroute.Quote, error)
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

func conversionCalls(settlement common.Address, amount *big.Int, route settlementroute.Quote) []executorCall {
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
	ctx context.Context, order executor.IReactorOrder, selected *fillPlan, settlement common.Address,
	encode func([]executorCall) ([]byte, error),
) ([]byte, time.Time, error) {
	final := order.Outputs[0].Token // executableOrderTerms already verified the common output token.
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
	routes, err := e.routing.Quotes(ctx, settlement, final, total, settlementroute.Terms{Minimum: required})
	if err != nil {
		return nil, time.Time{}, err
	}
	if len(routes) == 0 {
		return nil, time.Time{}, errors.Errorf("%s returned no executable route for %s -> %s with input %s", e.routing.Provider(), settlement.Hex(), final.Hex(), total)
	}
	if routes[0].Minimum.Cmp(required) < 0 {
		return nil, time.Time{}, errors.Errorf("%s route minimum %s is below required signed %s output %s", e.routing.Provider(), routes[0].Minimum, final.Hex(), required)
	}
	return e.selectFillRoute(ctx, encode, routes, settlement, total, required)
}

func (e *executionService) selectFillRoute(
	ctx context.Context, encode func([]executorCall) ([]byte, error), routes []settlementroute.Quote,
	settlement common.Address, amount, required *big.Int,
) ([]byte, time.Time, error) {
	provider := e.routing.Provider()
	preflight := len(routes) > 1 && routes[1].Minimum.Cmp(required) >= 0
	var failures []error
	for _, route := range routes {
		if route.Minimum.Cmp(required) < 0 {
			break
		}
		data, err := encode(conversionCalls(settlement, amount, route))
		if err != nil {
			return nil, time.Time{}, errors.Errorf("encode %s fill: %w", provider, err)
		}
		// The shared txmanager still estimates every transaction it sends. Preflight
		// multiple eligible routes here so a revert can fall back before submission.
		if preflight {
			if e.simulateFill == nil {
				return nil, time.Time{}, errors.Errorf("%s alternative fill preflight is not configured", provider)
			}
			routeCtx, cancel := context.WithDeadline(ctx, route.ValidUntil)
			err := e.simulateFill(routeCtx, data)
			cancel()
			if err != nil {
				observability.Log(ctx).V(1).Info("declining conversion fill route", "provider", provider, "exchange", route.Exchange,
					"minimumAmountOut", route.Minimum.String(), "reason", err.Error())
				failures = append(failures, errors.Errorf("%s: %w", route.Exchange, err))
				continue
			}
		}
		observability.Log(ctx).V(1).Info("selected atomic conversion fill route", "provider", provider, "exchange", route.Exchange,
			"settlementToken", settlement.Hex(), "settlementAmount", amount.String(), "minimumAmountOut", route.Minimum.String())
		return data, route.ValidUntil, nil
	}
	return nil, time.Time{}, errors.Errorf("no %s fill route passed Executor simulation: %w", provider, errors.Join(failures...))
}

func logConversionRetry(ctx context.Context, err error) {
	observability.Decline(ctx, "fill_conversion_unavailable", err.Error())
	observability.Log(ctx).Info("conversion route unavailable; retrying open order", "reason", err.Error())
}
