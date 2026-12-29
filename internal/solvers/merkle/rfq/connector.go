package rfq

import (
	"context"
	"math/big"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/connector"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
	"github.com/symbioticfi/vault-solver/internal/solvers/merkle/filler"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/morpho"
)

type discountResolver interface {
	resolveDiscount(ctx context.Context, id, recipeExecutor string) (*discounts.Resolved, error)
}

type builtFill struct {
	Calldata   []byte
	ValidUntil time.Time
	// Legs are the prepared connector swaps, in the order the Executor runs them.
	Legs []connector.Prepared
}

// buildFill wraps the prepared recipe calls in the RFQ Executor fill. Reactor delivers the
// awarded input to each connector through discountSwapInputs; executorData carries the recipes.
// sale is nil for an award; otherwise it signs the order and wraps the same fill in the borrower's call.
func buildFill(ctx context.Context, w *connector.Workflow, order executor.IReactorOrder, protocolSig []byte, sale *morpho.Sale, legs []filler.Leg, backend discountResolver) (builtFill, error) {
	token, required, err := orderTerms(order, w.Filler)
	if err != nil {
		return builtFill{}, err
	}
	requests := make([]connector.Request, 0, len(legs))
	totalIn := new(big.Int)
	for _, leg := range legs {
		amountIn := leg.AmountIn
		switch {
		case len(legs) == 1 && amountIn == nil:
			amountIn = order.Request.AmountIn
		case amountIn == nil || amountIn.Sign() <= 0:
			return builtFill{}, errors.Errorf("connector leg %s input %v is not positive", leg.Venue.Hex(), amountIn)
		}
		totalIn.Add(totalIn, amountIn)
		request := leg.Request(order.Request.TokenIn, amountIn, token)
		if sale != nil {
			request.Recipient = morpho.BundlesAddress
		}
		requests = append(requests, request)
	}
	if totalIn.Cmp(order.Request.AmountIn) != 0 {
		return builtFill{}, errors.Errorf("connector leg inputs sum to %s, not the signed order input %s", totalIn, order.Request.AmountIn)
	}
	prepared, err := w.PrepareLegs(ctx, requests, backend.resolveDiscount)
	if err != nil {
		return builtFill{}, err
	}
	return connector.BuildSettlement(ctx, prepared, func(prepared []connector.Prepared) (builtFill, error) {
		return validateConnectorFill(ctx, w, order, protocolSig, sale, requests, prepared, required)
	})
}

func validateConnectorFill(ctx context.Context, w *connector.Workflow, order executor.IReactorOrder, protocolSig []byte, sale *morpho.Sale, requests []connector.Request, prepared []connector.Prepared, required *big.Int) (builtFill, error) {
	calls := make([]executorCall, 0, len(prepared))
	discountInputs := make([]executor.IReactorDiscountSwapInput, 0, len(prepared))
	totalOut := new(big.Int)
	validUntil := time.Unix(order.Request.Deadline.Int64(), 0)
	for i, leg := range prepared {
		terms := leg.Terms
		calls = append(calls, executorCall{Target: leg.Call.Executor, Value: new(big.Int), Data: leg.Call.Data})
		discountInputs = append(discountInputs, executor.IReactorDiscountSwapInput{
			Adapter: requests[i].Venue,
			DiscountSwap: executor.ILiquidLaneAdapterDiscountSwap{
				Discount:        executor.ILiquidLaneAdapterDiscount{TokenToRedeem: terms.Swap.Discount.TokenToRedeem, Discount: terms.Swap.Discount.Discount, Signer: terms.Swap.Discount.Signer, Protocol: terms.Swap.Discount.Protocol, Nonce: terms.Swap.Discount.Nonce, Deadline: terms.Swap.Discount.Deadline},
				SignerSignature: terms.Swap.SignerSignature, ProtocolDeadline: terms.Swap.ProtocolDeadline,
			},
			ProtocolSignature: terms.Signature, Recipient: w.Filler, AmountIn: requests[i].AmountIn,
		})
		totalOut.Add(totalOut, leg.AmountOut)
		if terms.ValidUntil.Before(validUntil) {
			validUntil = terms.ValidUntil
		}
	}
	if totalOut.Cmp(required) < 0 {
		return builtFill{}, errors.Errorf("connector legs pay %s below the signed order output %s", totalOut, required)
	}
	data, err := executorCallsArgs.Pack(calls)
	if err != nil {
		return builtFill{}, errors.Errorf("encode recipe calls: %w", err)
	}
	encode := func(order executor.IReactorOrder, protocolSig []byte) ([]byte, error) {
		return executorBinding.TryPackFill(order, protocolSig, nil, discountInputs, data)
	}
	outer := ethereum.CallMsg{From: w.Signer, To: &w.Filler}
	if sale != nil {
		outer, err = sale.Sign(totalOut, validUntil, encode)
	} else {
		outer.Data, err = encode(order, protocolSig)
	}
	if err != nil {
		return builtFill{}, errors.Errorf("encode recipe fill: %w", err)
	}
	if err := w.ValidateCall(ctx, outer, prepared...); err != nil {
		return builtFill{}, errors.Errorf("validate outer RFQ recipe fill: %w", err)
	}
	return builtFill{Calldata: outer.Data, ValidUntil: validUntil, Legs: prepared}, nil
}
