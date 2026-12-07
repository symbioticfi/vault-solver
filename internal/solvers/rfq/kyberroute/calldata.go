package kyberroute

import (
	"bytes"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/bindings/kyberswap/router"
)

// The verified Ethereum router ignores this additional API Smart Settlement
// bit for its fee, permit, input and floor logic. Other nonzero flags affect
// the execution mode, funding, or fee policy and are outside this integration.
const smartSettlementFlag = 0x200

var routerBinding = router.NewMetaAggregationRouterV2()

func (c *Client) validateCalldata(data []byte, trade terms, estimate *big.Int) (*big.Int, error) {
	call, err := decodeSwap(data)
	if err != nil {
		return nil, err
	}
	desc := call.Desc
	if call.CallTarget != c.swapExecutor || call.ApproveTarget != (common.Address{}) || len(call.TargetData) == 0 {
		return nil, errors.Errorf("KyberSwap swap target/approve target/data size %s/%s/%d must be %s/zero/nonempty",
			call.CallTarget.Hex(), call.ApproveTarget.Hex(), len(call.TargetData), c.swapExecutor.Hex())
	}
	flags := desc.Flags.Uint64()
	if !desc.Flags.IsUint64() || (flags != 0 && flags != smartSettlementFlag) {
		return nil, errors.Errorf("KyberSwap swap flags %s are not exact input with optional Smart Settlement", desc.Flags)
	}
	if desc.SrcToken != trade.from || desc.DstToken != trade.to || desc.DstReceiver != c.executor || desc.Amount.Cmp(trade.amount) != 0 {
		return nil, errors.Errorf("KyberSwap swap tokens, recipient and amount %s/%s/%s/%s differ from %s/%s/%s/%s",
			desc.SrcToken.Hex(), desc.DstToken.Hex(), desc.DstReceiver.Hex(), desc.Amount,
			trade.from.Hex(), trade.to.Hex(), c.executor.Hex(), trade.amount)
	}
	if len(desc.SrcReceivers) != 1 || len(desc.SrcAmounts) != 1 || desc.SrcReceivers[0] != c.swapExecutor || desc.SrcAmounts[0].Cmp(trade.amount) != 0 {
		return nil, errors.Errorf("KyberSwap source receivers %v and amounts %v must send exactly %s to %s",
			desc.SrcReceivers, desc.SrcAmounts, trade.amount, c.swapExecutor.Hex())
	}
	if len(desc.Permit) != 0 || len(desc.FeeReceivers) != 0 || len(desc.FeeAmounts) != 0 {
		return nil, errors.Errorf("KyberSwap swap contains %d permit bytes, %d fee receivers and %d fee amounts, expected zero",
			len(desc.Permit), len(desc.FeeReceivers), len(desc.FeeAmounts))
	}
	// KyberSwap rounds the floor down to the output token's base unit.
	floor := new(big.Int).Mul(estimate, big.NewInt(basisPoints-trade.bps))
	floor.Quo(floor, big.NewInt(basisPoints))
	if desc.MinReturnAmount.Sign() <= 0 || desc.MinReturnAmount.Cmp(estimate) > 0 || desc.MinReturnAmount.Cmp(floor) < 0 {
		return nil, errors.Errorf("KyberSwap swap minimum %s must be positive and between %s and %s for %d bps",
			desc.MinReturnAmount, floor, estimate, trade.bps)
	}
	return desc.MinReturnAmount, nil
}

func decodeSwap(data []byte) (router.MetaAggregationRouterV2SwapExecutionParams, error) {
	var result struct {
		Execution router.MetaAggregationRouterV2SwapExecutionParams
	}
	if len(data) < 4 {
		return result.Execution, errors.Errorf("KyberSwap swap calldata length %d is below selector length 4", len(data))
	}
	contract := routerBinding.GetABI()
	method, err := contract.MethodById(data[:4])
	if err != nil {
		return result.Execution, errors.Errorf("KyberSwap swap calldata selector %x is not admitted", data[:4])
	}
	values, err := method.Inputs.Unpack(data[4:])
	if err != nil {
		return result.Execution, errors.Errorf("decode KyberSwap swap calldata: %w", err)
	}
	if err := method.Inputs.Copy(&result, values); err != nil {
		return result.Execution, errors.Errorf("decode KyberSwap swap arguments: %w", err)
	}
	canonical, err := routerBinding.TryPackSwap(result.Execution)
	if err != nil {
		return result.Execution, errors.Errorf("re-encode KyberSwap swap calldata: %w", err)
	}
	if !bytes.Equal(data, canonical) {
		return result.Execution, errors.New("KyberSwap swap calldata is not canonical")
	}
	return result.Execution, nil
}
