package rfq

import (
	"math/big"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/execution"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/permit"
)

var (
	executorABI       = mustExecutorABI()
	executorCallsArgs = executorCallArguments()
)

func mustExecutorABI() abi.ABI {
	parsed, err := executor.ExecutorMetaData.ParseABI()
	if err != nil {
		panic("rfq: parse executor ABI: " + err.Error())
	}
	return *parsed
}

// orderTupleArgs decodes the backend's `encodedOrder` — an ABI-encoded single Order tuple, identical
// to fill()'s first argument type.
var orderTupleArgs = abi.Arguments{{Type: fillOrderType()}}

func fillOrderType() abi.Type {
	m, ok := executorABI.Methods["fill"]
	if !ok || len(m.Inputs) == 0 {
		panic("rfq: executor ABI missing fill(order, ...)")
	}
	return m.Inputs[0].Type
}

// executorCall mirrors the Executor's (address target, uint256 value, bytes data) callback tuple.
type executorCall = execution.Call

func executorCallArguments() abi.Arguments {
	t, err := abi.NewType("tuple[]", "", []abi.ArgumentMarshaling{
		{Name: "target", Type: "address"},
		{Name: "value", Type: "uint256"},
		{Name: "data", Type: "bytes"},
	})
	if err != nil {
		panic("rfq: build executorData type: " + err.Error())
	}
	return abi.Arguments{{Type: t}}
}

// decodeOrder decodes a backend-provided ABI-encoded Reactor order into the typed struct fill expects.
func decodeOrder(encoded []byte) (executor.IReactorOrder, error) {
	vals, err := orderTupleArgs.Unpack(encoded)
	if err != nil {
		return executor.IReactorOrder{}, errors.Errorf("decode order: %w", err)
	}
	if len(vals) != 1 {
		return executor.IReactorOrder{}, errors.Errorf("decode order: got %d values, want 1", len(vals))
	}
	out, ok := abi.ConvertType(vals[0], new(executor.IReactorOrder)).(*executor.IReactorOrder)
	if !ok {
		return executor.IReactorOrder{}, errors.Errorf("decode order: cannot convert %T to IReactorOrder", vals[0])
	}
	return *out, nil
}

// Legacy native Executors run both funding arrays automatically. Upgraded
// Executors use the arrays for Reactor funding and run only explicit callbacks.
func encodeFill(
	order executor.IReactorOrder,
	protocolSig []byte,
	swaps []executor.IReactorSwapInput,
	discountSwaps []executor.IReactorDiscountSwapInput,
	explicit bool,
	auth *permit.Authorization,
) ([]byte, error) {
	var calls []executorCall
	if explicit {
		for _, input := range swaps {
			swap := input.Swap
			call, err := execution.Swap(input.Adapter, swap.Recipient, swap.TokenIn, swap.AmountIn, swap.AmountOut)
			if err != nil {
				return nil, err
			}
			calls = append(calls, call)
		}
		for _, input := range discountSwaps {
			swap := input.DiscountSwap
			call, err := execution.Discount(&discounts.Signed{
				Adapter: input.Adapter, Terms: discounts.SignedTerms(swap.Discount),
				SignerSignature: swap.SignerSignature, ProtocolDeadline: swap.ProtocolDeadline,
				ProtocolSignature: input.ProtocolSignature,
			}, input.Recipient, input.AmountIn)
			if err != nil {
				return nil, err
			}
			calls = append(calls, call)
		}
	}
	executorData, err := executorCallsArgs.Pack(calls)
	if err != nil {
		return nil, errors.Errorf("encode executor calls: %w", err)
	}
	data, err := auth.PackFill(order, protocolSig, swaps, discountSwaps, executorData)
	if err != nil {
		return nil, errors.Errorf("encode fill: %w", err)
	}
	return data, nil
}

// directSwaps maps a strategy's direct (non-discount) legs to the Executor's SwapInputs: each carries
// its adapter and the per-adapter Swap tuple. The executor itself is the swap recipient (it forwards
// outputs to the Reactor). Mirrors the swapInputs build in execution.ts (#submitOrder).
func directSwaps(selected *fillPlan, tokenIn, executorAddr common.Address) []executor.IReactorSwapInput {
	swaps := make([]executor.IReactorSwapInput, 0, len(selected.Legs))
	for _, leg := range selected.Legs {
		if leg.DiscountID != nil {
			continue // discount legs are built separately
		}
		swaps = append(swaps, executor.IReactorSwapInput{
			Adapter: leg.Adapter,
			Swap: executor.ILiquidLaneAdapterSwap{
				Recipient: executorAddr,
				TokenIn:   tokenIn,
				AmountIn:  new(big.Int).Set(leg.AmountIn),
				AmountOut: new(big.Int).Set(leg.AmountOut),
			},
		})
	}
	return swaps
}
