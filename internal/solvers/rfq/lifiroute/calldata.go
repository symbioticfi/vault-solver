package lifiroute

import (
	"bytes"
	"math/big"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/bindings/lifi/feeforwarder"
	"github.com/symbioticfi/vault-solver/api/bindings/lifi/swapfacet"
	"github.com/symbioticfi/vault-solver/api/lifirouting"
)

var (
	swapABI   = mustABI(&swapfacet.GenericSwapFacetV3MetaData)
	feeMethod = mustABI(&feeforwarder.FeeForwarderMetaData).Methods["forwardERC20Fees"]
)

func mustABI(metadata *bind.MetaData) *abi.ABI {
	out, err := metadata.ParseABI()
	if err != nil {
		panic("parse LI.FI ABI: " + err.Error())
	}
	return out
}

type swapArguments struct {
	TransactionId [32]byte
	Integrator    string
	Referrer      string
	Receiver      common.Address
	MinAmountOut  *big.Int
}

type singleSwapArguments struct {
	swapArguments

	SwapData swapfacet.LibSwapSwapData
}

type multipleSwapArguments struct {
	swapArguments

	SwapData []swapfacet.LibSwapSwapData
}

func (c *Client) validateCalldata(data []byte, included []lifirouting.IncludedStep, route terms) error {
	method, err := swapABI.MethodById(data[:4])
	if err != nil {
		return errors.Errorf("LI.FI selector %x is not an admitted ERC20 swap method", data[:4])
	}
	vals, err := canonicalArgs(method.Inputs, data[4:])
	if err != nil {
		return errors.Errorf("LI.FI swap calldata: %w", err)
	}
	var decoded swapArguments
	var swaps []swapfacet.LibSwapSwapData
	switch method.Name {
	case "swapTokensSingleV3ERC20ToERC20":
		var args singleSwapArguments
		if err := method.Inputs.Copy(&args, vals); err != nil {
			return errors.Errorf("LI.FI single swap arguments: %w", err)
		}
		decoded, swaps = args.swapArguments, []swapfacet.LibSwapSwapData{args.SwapData}
	case "swapTokensMultipleV3ERC20ToERC20":
		var args multipleSwapArguments
		if err := method.Inputs.Copy(&args, vals); err != nil {
			return errors.Errorf("LI.FI multiple swap arguments: %w", err)
		}
		decoded, swaps = args.swapArguments, args.SwapData
	default:
		return errors.Errorf("LI.FI method %q is not an admitted ERC20 swap", method.Name)
	}
	if decoded.Receiver != c.executor || decoded.MinAmountOut.Cmp(route.minimum) != 0 {
		return errors.Errorf("LI.FI calldata receiver/minimum %s/%s differs from executor/quoted minimum %s/%s",
			decoded.Receiver.Hex(), decoded.MinAmountOut, c.executor.Hex(), route.minimum)
	}

	if len(swaps) != len(included) || len(swaps) < 1 || len(swaps) > 2 {
		return errors.Errorf("LI.FI calldata has %d calls and quote has %d steps, want one swap with at most one fee step",
			len(swaps), len(included))
	}
	swapIndex := len(swaps) - 1
	dex := &swaps[swapIndex]
	dexStep := &included[swapIndex]
	if err := validateSwap(dex, dexStep, route, swapIndex == 0); err != nil {
		return err
	}
	if swapIndex == 1 {
		return c.validateFee(&swaps[0], &included[0], route, dex.FromAmount)
	}
	return nil
}

func validateSwap(swap *swapfacet.LibSwapSwapData, step *lifirouting.IncludedStep, route terms, deposit bool) error {
	policy := route.exchange
	if step.Type != "swap" || step.Tool != policy.name || swap.CallTo != policy.target || swap.ApproveTo != policy.spender ||
		!bytes.HasPrefix(swap.CallData, policy.selector[:]) {
		return errors.Errorf("LI.FI swap call type/tool %q/%q, target/spender %s/%s and calldata prefix %x differ from configured route",
			step.Type, step.Tool, swap.CallTo.Hex(), swap.ApproveTo.Hex(), swap.CallData[:min(len(swap.CallData), 4)])
	}
	if swap.SendingAssetId != route.inputToken || swap.ReceivingAssetId != route.outputToken {
		return errors.Errorf("LI.FI swap calldata pair %s -> %s differs from %s -> %s",
			swap.SendingAssetId.Hex(), swap.ReceivingAssetId.Hex(), route.inputToken.Hex(), route.outputToken.Hex())
	}
	if swap.RequiresDeposit != deposit || swap.FromAmount.Sign() <= 0 ||
		deposit && swap.FromAmount.Cmp(route.input) != 0 || !deposit && swap.FromAmount.Cmp(route.input) >= 0 {
		return errors.Errorf("LI.FI swap input %s and deposit %t are inconsistent with settlement %s and deposit %t",
			swap.FromAmount, swap.RequiresDeposit, route.input, deposit)
	}
	if !matchingStep(step, route.inputToken, route.outputToken, swap.FromAmount) {
		return errors.Errorf("LI.FI swap step does not match Ethereum %s -> %s for %s",
			route.inputToken.Hex(), route.outputToken.Hex(), swap.FromAmount)
	}
	return nil
}

func (c *Client) validateFee(swap *swapfacet.LibSwapSwapData, step *lifirouting.IncludedStep, route terms, dexInput *big.Int) error {
	if step.Type != "protocol" || step.Tool != "feeCollection" || swap.CallTo != c.feeForwarder ||
		swap.ApproveTo != c.feeForwarder || !bytes.HasPrefix(swap.CallData, feeMethod.ID) {
		return errors.Errorf("LI.FI fee step %q/%q target/spender %s/%s do not match configured forwarder %s",
			step.Type, step.Tool, swap.CallTo.Hex(), swap.ApproveTo.Hex(), c.feeForwarder.Hex())
	}
	if swap.SendingAssetId != route.inputToken || swap.ReceivingAssetId != route.inputToken ||
		swap.FromAmount.Cmp(route.input) != 0 || !swap.RequiresDeposit ||
		!matchingStep(step, route.inputToken, route.inputToken, route.input) {
		return errors.Errorf("LI.FI fee step assets %s/%s, amount %s, deposit %t do not match exact %s deposit of %s",
			swap.SendingAssetId.Hex(), swap.ReceivingAssetId.Hex(), swap.FromAmount, swap.RequiresDeposit, route.input, route.inputToken.Hex())
	}
	vals, err := canonicalArgs(feeMethod.Inputs, swap.CallData[4:])
	if err != nil {
		return errors.Errorf("LI.FI fee calldata: %w", err)
	}
	var args struct {
		Token         common.Address
		Distributions []feeforwarder.FeeForwarderFeeDistribution
	}
	if err := feeMethod.Inputs.Copy(&args, vals); err != nil {
		return errors.Errorf("LI.FI fee arguments: %w", err)
	}
	if args.Token != route.inputToken || len(args.Distributions) == 0 {
		return errors.Errorf("LI.FI fee transfer has token %s and %d recipients, expected %s and at least one recipient",
			args.Token.Hex(), len(args.Distributions), route.inputToken.Hex())
	}
	total := new(big.Int)
	for _, fee := range args.Distributions {
		if fee.Recipient == (common.Address{}) || fee.Amount.Sign() <= 0 {
			return errors.Errorf("LI.FI fee recipient %s or amount %s is invalid", fee.Recipient.Hex(), fee.Amount)
		}
		total.Add(total, fee.Amount)
	}
	expected := new(big.Int).Sub(route.input, dexInput)
	if total.Cmp(expected) != 0 {
		return errors.Errorf("LI.FI calldata fee %s differs from settlement minus swap input %s", total, expected)
	}
	return nil
}

func matchingStep(step *lifirouting.IncludedStep, inputToken, outputToken common.Address, amount *big.Int) bool {
	action := &step.Action
	return action.FromChainId == ethereumMainnet && action.ToChainId == ethereumMainnet &&
		action.FromToken.ChainId == ethereumMainnet && action.ToToken.ChainId == ethereumMainnet &&
		sameAddress(action.FromToken.Address, inputToken) && sameAddress(action.ToToken.Address, outputToken) &&
		action.FromAmount == amount.String() && step.Estimate.FromAmount == amount.String()
}

func canonicalArgs(inputs abi.Arguments, data []byte) ([]any, error) {
	values, err := inputs.Unpack(data)
	if err != nil {
		return nil, errors.Errorf("unpack: %w", err)
	}
	canonical, err := inputs.Pack(values...)
	if err != nil {
		return nil, errors.Errorf("rebuild: %w", err)
	}
	if !bytes.Equal(canonical, data) {
		return nil, errors.New("contains noncanonical data")
	}
	return values, nil
}
