// Package morpho checks and encodes RFQ orders that repay a Morpho loan with its collateral.
package morpho

import (
	"math/big"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/morpho/executor"
	rfqexecutor "github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/execution"
)

var (
	executorBinding = executor.NewLiquidLaneMorphoExecutor()
	executeInputs   = executorBinding.GetABI().Methods["execute"].Inputs
	// The backend's morphoOrder is abi.encode(Order, Signature authorization), as execute takes them.
	morphoOrderArgs = abi.Arguments{executeInputs[0], executeInputs[2]}
)

// Order is a checked loan order.
type Order struct {
	signed        executor.IMorphoReactorOrder
	authorization executor.Signature
	signature     []byte
}

// ParseOrder decodes the backend's morphoOrder and checks that the borrower signed the sale that order prices.
// award is the sum of the order's final outputs, already checked to share one token.
func ParseOrder(encoded string, order rfqexecutor.IReactorOrder, award *big.Int, morphoExecutor common.Address) (*Order, error) {
	if morphoExecutor == (common.Address{}) {
		return nil, errors.New("order repays a Morpho loan, but morphoExecutor is not configured")
	}
	data, err := hexutil.Decode(encoded)
	if err != nil {
		return nil, errors.Errorf("invalid morphoOrder: %w", err)
	}
	values, err := morphoOrderArgs.Unpack(data)
	if err != nil {
		return nil, errors.Errorf("decode morphoOrder: %w", err)
	}
	signed := *abi.ConvertType(values[0], new(executor.IMorphoReactorOrder)).(*executor.IMorphoReactorOrder)
	request := order.Request
	switch {
	case signed.Filler != morphoExecutor:
		return nil, errors.Errorf("Morpho order filler %s is not morphoExecutor %s", signed.Filler.Hex(), morphoExecutor.Hex())
	case signed.Borrower != order.Swapper:
		return nil, errors.Errorf("Morpho order borrower %s is not the order swapper %s", signed.Borrower.Hex(), order.Swapper.Hex())
	case signed.AmountIn.Cmp(request.AmountIn) != 0:
		return nil, errors.Errorf("Morpho order amountIn %s is not the order input %s", signed.AmountIn, request.AmountIn)
	case len(request.Outputs) != 1 || request.Outputs[0].Token != order.Outputs[0].Token:
		return nil, errors.New("loan order must request exactly one output in the token of its final outputs")
	case signed.AmountOut.Cmp(request.Outputs[0].Amount) != 0:
		return nil, errors.Errorf("Morpho order amountOut %s is not the requested output %s", signed.AmountOut, request.Outputs[0].Amount)
	case signed.Deadline.Cmp(request.Deadline) != 0:
		return nil, errors.Errorf("Morpho order deadline %s is not the order deadline %s", signed.Deadline, request.Deadline)
	case award.Cmp(signed.AmountOut) < 0:
		return nil, errors.Errorf("order pays %s below the Morpho order amountOut %s", award, signed.AmountOut)
	}
	return &Order{
		signed: signed, authorization: *abi.ConvertType(values[1], new(executor.Signature)).(*executor.Signature),
		signature: order.SwapperSignature,
	}, nil
}

// PackFill encodes the morphoExecutor call whose calls sell the collateral it receives. All they bring is paid out.
func (o *Order) PackFill(calls []execution.Call) ([]byte, error) {
	callback := make([]executor.IExecutorCall, len(calls))
	for i, call := range calls {
		callback[i] = executor.IExecutorCall(call)
	}
	return executorBinding.TryPackExecute(o.signed, o.signature, o.authorization, callback)
}
