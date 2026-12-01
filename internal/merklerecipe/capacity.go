// Package merklerecipe holds recipe analysis shared by the Merkle solvers.
package merklerecipe

import (
	"bytes"
	"context"
	"encoding/hex"
	"math/big"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"

	"github.com/symbioticfi/vault-solver/api/bindings/merkle/aavev4liquidity"
)

var queryArguments = recipes.Arguments("address", "bytes", "uint256[]", "uint256")

var maxUint256 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))

// balanceOfSelector is ERC-20 balanceOf(address).
var balanceOfSelector = []byte{0x70, 0xa0, 0x82, 0x31}

var aaveV4 = aavev4liquidity.NewAaveV4Liquidity()

// spokeLiquiditySelector is AaveV4Liquidity.liquidity(spoke, reserveId, account), the limit an Aave
// V4 funding source reads.
var spokeLiquiditySelector = aaveV4.PackLiquidity(common.Address{}, new(big.Int), common.Address{})[:4]

// FundingCapacity is how much of token one run of the recipe can put together for account: cash,
// the account's balance the caller already read at block, plus what every committed withdrawal may
// pull.
//
// A funding recipe tops the balance up from its sources in order. Each source withdraws
// min(shortfall, limit), where shortfall is the amount wanted less the account's live balance of
// token, and limit is that source's own bound (what the venue can pay, a cap, ...). The limits are
// found by reading the recipe backwards from its managed steps, then evaluated once from the
// recipe's own queries at block. Nothing is simulated and nothing is guessed. This mirrors the
// estimate rfq-backend publishes as maxAssets.
//
// Aave V4 spokes on one hub draw on the same hub liquidity, and each spoke's limit reports all of
// it. Their limits are therefore capped together at that hub asset's liquidity, in recipe order.
//
// The result is an estimate at one block: the executor still enforces every step when it runs, and
// a source can pay less by then. Sources of any other kind that share liquidity are still counted
// in full each; SimulatedFunding, which runs the withdrawals, has no such gap and is preferred. An
// error means the recipe's funding could not be read this way; callers fall back to cash.
func FundingCapacity(ctx context.Context, chain provider.Reader, executor common.Address, block *big.Int, recipe recipes.Recipe, token, account common.Address, cash *big.Int) (*big.Int, error) {
	found, err := scanFunding(recipe, token, account)
	if err != nil {
		return nil, err
	}
	limits := found.limits
	recipe.Queries = found.queries
	run := evaluation{ctx: ctx, chain: chain, executor: executor, block: block, recipe: recipe, results: make(map[uint64]*big.Int)}
	capacity := new(big.Int).Set(cash)
	left := make(map[hubAsset]*big.Int)
	for _, limit := range limits {
		value, err := run.value(limit.value, uint64(len(recipe.Steps)))
		if err != nil {
			return nil, err
		}
		if limit.spoke != nil && value.Sign() > 0 {
			pool, liquidity, err := run.hubLiquidity(*limit.spoke, token)
			if err != nil {
				return nil, err
			}
			if remaining, shared := left[pool]; shared {
				liquidity = remaining
			}
			if value.Cmp(liquidity) > 0 {
				value = liquidity
			}
			left[pool] = new(big.Int).Sub(liquidity, value)
		}
		if capacity.Add(capacity, value).Cmp(maxUint256) > 0 {
			return new(big.Int).Set(maxUint256), nil
		}
	}
	return capacity, nil
}

// fundingLimit is one source's bound, with the Aave V4 spoke reserve it reads when it is one.
type fundingLimit struct {
	value recipes.Value
	spoke *spokeReserve
}

type spokeReserve struct {
	spoke     common.Address
	reserveID *big.Int
}

// hubAsset is one asset of one Aave V4 hub: the liquidity every spoke listing it withdraws from.
type hubAsset struct {
	hub   common.Address
	asset uint16
}

// funding is what a recipe's withdrawals towards one balance look like to a reader.
type funding struct {
	queries [][]byte // Unbound equivalents used only for the read-only capacity estimate.
	// limits holds each distinct limit expression once: two steps reading the same source share
	// one snapshot.
	limits []fundingLimit
	// steps is how many leading steps reach the last withdrawal, 0 when the recipe has none.
	steps uint64
	// targets are the inputs the shortfalls are measured against: the amount wanted.
	targets map[uint64]bool
}

// scanFunding finds every withdrawal the recipe may make towards account's balance of token.
func scanFunding(recipe recipes.Recipe, token, account common.Address) (funding, error) {
	found := funding{queries: append([][]byte(nil), recipe.Queries...), targets: make(map[uint64]bool)}
	estimate := recipe
	estimate.Queries = found.queries
	paid := make(map[uint64]bool)
	inspection, err := recipes.Inspect(recipe)
	if err != nil {
		return found, err
	}
	seen := make(map[string]bool)
	for _, slot := range inspection.Slots {
		if slot.Operation != recipes.Manage {
			continue
		}
		candidates := []recipes.Value{slot.Gate}
		for _, bindings := range slot.Bindings {
			for _, binding := range bindings {
				candidates = append(candidates, binding.Value)
			}
		}
		for _, candidate := range candidates {
			index, ok := resultIndex(recipe, candidate, uint64(slot.StepIndex))
			if !ok {
				continue
			}
			limit := candidate
			var target recipes.Value
			if recipe.Steps[index][0] == recipes.Min {
				operands, err := recipes.Operands(recipe, uint(index))
				if err != nil {
					return found, err
				}
				limit = operands[1]
				var short bool
				target, short = shortfallTarget(recipe, operands[0], token, account, index, paid)
				if !short {
					limit = operands[0]
					if target, short = shortfallTarget(recipe, operands[1], token, account, index, paid); !short {
						continue
					}
				}
			} else {
				bound, short, err := cappedFundingRead(recipe, candidate, uint64(slot.StepIndex), token, account, paid)
				if err != nil {
					return found, err
				}
				if !short {
					continue
				}
				target = bound.target
				found.queries[bound.query] = bound.uncapped
			}
			paid[index] = true
			found.steps = uint64(slot.StepIndex) + 1
			if target.Source == recipes.Input && target.Value.IsUint64() {
				found.targets[target.Value.Uint64()] = true
			}
			key, err := expressionKey(estimate, limit, uint64(slot.StepIndex))
			if err != nil {
				return found, err
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			spokes := make(map[string]spokeReserve)
			if err := spokeReads(estimate, limit, uint64(slot.StepIndex), spokes); err != nil {
				return found, err
			}
			if len(spokes) > 1 {
				return found, errors.Errorf("funding limit at step %d reads %d Aave V4 spoke reserves; which hub caps it is ambiguous", index, len(spokes))
			}
			bound := fundingLimit{value: limit}
			for _, spoke := range spokes {
				bound.spoke = &spoke
			}
			found.limits = append(found.limits, bound)
		}
	}
	return found, nil
}

// resultIndex is the step a result value refers to, when it is an earlier step.
func resultIndex(recipe recipes.Recipe, value recipes.Value, before uint64) (uint64, bool) {
	if value.Source != recipes.Result || value.Value == nil || !value.Value.IsUint64() {
		return 0, false
	}
	index := value.Value.Uint64()
	return index, index < before && index < uint64(len(recipe.Steps)) && len(recipe.Steps[index]) > 0
}

// shortfallTarget reports whether value is what account still lacks of token: some amount less the
// account's live balance, a saturating subtraction of a balanceOf(account) read on token. It
// returns that amount, the target the recipe tops the balance up to.
func shortfallTarget(recipe recipes.Recipe, value recipes.Value, token, account common.Address, before uint64, paid map[uint64]bool) (recipes.Value, bool) {
	index, ok := resultIndex(recipe, value, before)
	if !ok || recipe.Steps[index][0] != recipes.SaturatingSub {
		return recipes.Value{}, false
	}
	operands, err := recipes.Operands(recipe, uint(index))
	if err != nil {
		return recipes.Value{}, false
	}
	return operands[0], fundingBalance(recipe, operands[1], token, account, index, paid)
}

func fundingBalance(recipe recipes.Recipe, value recipes.Value, token, account common.Address, before uint64, paid map[uint64]bool) bool {
	index, ok := resultIndex(recipe, value, before)
	if !ok {
		return false
	}
	if recipe.Steps[index][0] == recipes.Add {
		operands, err := recipes.Operands(recipe, uint(index))
		if err != nil {
			return false
		}
		for i, operand := range operands {
			withdrawal, isEarlier := resultIndex(recipe, operand, index)
			if isEarlier && paid[withdrawal] && fundingBalance(recipe, operands[1-i], token, account, index, paid) {
				return true
			}
		}
		return false
	}
	if recipe.Steps[index][0] != recipes.Read {
		return false
	}
	query, err := queryIndex(recipe, index)
	if err != nil {
		return false
	}
	decoded, err := queryArguments.Unpack(recipe.Queries[query])
	if err != nil {
		return false
	}
	target, data, bindings, offset := decoded[0].(common.Address), decoded[1].([]byte), decoded[2].([]*big.Int), decoded[3].(*big.Int)
	return target == token && len(bindings) == 0 && offset.Sign() == 0 && bytes.Equal(data, balanceOfCall(account))
}

type cappedRead struct {
	target   recipes.Value
	query    uint64
	uncapped []byte
}

// Capped liquidity readers expose an equivalent overload without the final shortfall word.
var cappedLiquidity = map[[4]byte]struct {
	offset   int
	selector [4]byte
}{
	{0xb5, 0x44, 0xe3, 0xd7}: {offset: 100, selector: [4]byte{0xd6, 0x71, 0x15, 0x97}}, // Aave V3
	{0x06, 0x9b, 0x73, 0x63}: {offset: 100, selector: [4]byte{0x22, 0x19, 0x6d, 0x40}}, // Aave V4
	{0x62, 0xad, 0xf2, 0xc9}: {offset: 68, selector: [4]byte{0xb2, 0x21, 0x72, 0x81}},  // ERC-4626
	{0xd6, 0xbb, 0x8e, 0xdf}: {offset: 228, selector: [4]byte{0x6b, 0x41, 0x66, 0x7b}}, // Morpho Blue
}

func cappedFundingRead(recipe recipes.Recipe, value recipes.Value, before uint64, token, account common.Address, paid map[uint64]bool) (cappedRead, bool, error) {
	index, ok := resultIndex(recipe, value, before)
	if !ok {
		return cappedRead{}, false, nil
	}
	if recipe.Steps[index][0] == recipes.MulDiv {
		// Passive Aave funding multiplies the capped amount by its debt-free predicate.
		operands, err := recipes.Operands(recipe, uint(index))
		if err != nil {
			return cappedRead{}, false, err
		}
		return cappedFundingRead(recipe, operands[0], index, token, account, paid)
	}
	if recipe.Steps[index][0] != recipes.Read {
		return cappedRead{}, false, nil
	}
	query, err := queryIndex(recipe, index)
	if err != nil {
		return cappedRead{}, false, err
	}
	decoded, err := queryArguments.Unpack(recipe.Queries[query])
	if err != nil {
		return cappedRead{}, false, errors.Errorf("decode query %d: %w", query, err)
	}
	target, data, bindings, offset := decoded[0].(common.Address), decoded[1].([]byte), decoded[2].([]*big.Int), decoded[3].(*big.Int)
	if len(data) < 4 || len(bindings) != 1 || offset.Sign() > 0 {
		return cappedRead{}, false, nil
	}
	reader, ok := cappedLiquidity[[4]byte(data[:4])]
	if !ok || len(data) != reader.offset+32 {
		return cappedRead{}, false, nil
	}
	binding := bindings[0].FillBytes(make([]byte, 32))
	if new(big.Int).SetBytes(binding[:4]).Uint64() != uint64(reader.offset) {
		return cappedRead{}, false, nil
	}
	shortfall := recipes.Value{Source: binding[4], Value: new(big.Int).SetBytes(binding[5:])}
	principal, ok := shortfallTarget(recipe, shortfall, token, account, index, paid)
	if !ok {
		return cappedRead{}, false, nil
	}
	uncapped := append(bytes.Clone(reader.selector[:]), data[4:reader.offset]...)
	encoded, err := queryArguments.Pack(target, uncapped, []*big.Int{}, offset)
	if err != nil {
		return cappedRead{}, false, errors.Errorf("encode uncapped query %d: %w", query, err)
	}
	return cappedRead{target: principal, query: query, uncapped: encoded}, true, nil
}

func balanceOfCall(account common.Address) []byte {
	return append(bytes.Clone(balanceOfSelector), common.LeftPadBytes(account.Bytes(), 32)...)
}

// queryIndex is the query a Read step runs.
func queryIndex(recipe recipes.Recipe, step uint64) (uint64, error) {
	payload := recipe.Steps[step][1:]
	if len(payload) != 32 {
		return 0, errors.Errorf("read step %d has a %d-byte payload", step, len(payload))
	}
	query := new(big.Int).SetBytes(payload)
	if !query.IsUint64() || query.Uint64() >= uint64(len(recipe.Queries)) {
		return 0, errors.Errorf("read step %d names query %s of %d", step, query, len(recipe.Queries))
	}
	return query.Uint64(), nil
}

// expressionKey names a value by what it computes, so the same expression reached through different
// steps is recognised as one.
func expressionKey(recipe recipes.Recipe, value recipes.Value, before uint64) (string, error) {
	switch value.Source {
	case recipes.Literal:
		return "literal:" + value.Value.String(), nil
	case recipes.Input:
		return "input:" + value.Value.String(), nil
	}
	index, ok := resultIndex(recipe, value, before)
	if !ok {
		return "", errors.Errorf("funding limit refers to step %v, which is not an earlier step", value.Value)
	}
	operation := recipe.Steps[index][0]
	if operation == recipes.Read {
		query, err := queryIndex(recipe, index)
		if err != nil {
			return "", err
		}
		return "read:" + hex.EncodeToString(recipe.Queries[query]), nil
	}
	if operation > recipes.MulDiv {
		return "", errors.Errorf("funding limit depends on step %d, which is not a read or arithmetic (operation %d)", index, operation)
	}
	operands, err := recipes.Operands(recipe, uint(index))
	if err != nil {
		return "", err
	}
	keys := make([]string, len(operands))
	for i, operand := range operands {
		if keys[i], err = expressionKey(recipe, operand, index); err != nil {
			return "", err
		}
	}
	return strconv.Itoa(int(operation)) + "(" + strings.Join(keys, ",") + ")", nil
}

// spokeReads collects the Aave V4 spoke reserves value reads through AaveV4Liquidity.liquidity,
// keyed by query. expressionKey has already checked that value is reads and arithmetic only.
func spokeReads(recipe recipes.Recipe, value recipes.Value, before uint64, found map[string]spokeReserve) error {
	index, ok := resultIndex(recipe, value, before)
	if !ok {
		return nil
	}
	if recipe.Steps[index][0] != recipes.Read {
		operands, err := recipes.Operands(recipe, uint(index))
		if err != nil {
			return err
		}
		for _, operand := range operands {
			if err := spokeReads(recipe, operand, index, found); err != nil {
				return err
			}
		}
		return nil
	}
	query, err := queryIndex(recipe, index)
	if err != nil {
		return err
	}
	decoded, err := queryArguments.Unpack(recipe.Queries[query])
	if err != nil {
		return errors.Errorf("decode query %d: %w", query, err)
	}
	data, bindings, offset := decoded[1].([]byte), decoded[2].([]*big.Int), decoded[3].(*big.Int)
	if len(data) == 100 && bytes.Equal(data[:4], spokeLiquiditySelector) && len(bindings) == 0 && offset.Sign() == 0 {
		found[string(recipe.Queries[query])] = spokeReserve{spoke: common.BytesToAddress(data[4:36]), reserveID: new(big.Int).SetBytes(data[36:68])}
	}
	return nil
}

// evaluation computes recipe values the way the executor does, from reads at one pinned block.
type evaluation struct {
	ctx      context.Context //nolint:containedctx // Lives for one FundingCapacity call.
	chain    provider.Reader
	executor common.Address
	block    *big.Int
	recipe   recipes.Recipe
	results  map[uint64]*big.Int
}

func (e *evaluation) value(value recipes.Value, before uint64) (*big.Int, error) {
	switch value.Source {
	case recipes.Literal:
		return value.Value, nil
	case recipes.Input:
		// A limit that scales with a keeper input has no single value to publish.
		return nil, errors.Errorf("funding limit depends on keeper input %s", value.Value)
	}
	index, ok := resultIndex(e.recipe, value, before)
	if !ok {
		return nil, errors.Errorf("funding limit refers to step %v, which is not an earlier step", value.Value)
	}
	if result, done := e.results[index]; done {
		return result, nil
	}
	result, err := e.step(index)
	if err != nil {
		return nil, err
	}
	e.results[index] = result
	return result, nil
}

func (e *evaluation) step(index uint64) (*big.Int, error) {
	operation := e.recipe.Steps[index][0]
	if operation == recipes.Read {
		return e.read(index)
	}
	if operation > recipes.MulDiv {
		return nil, errors.Errorf("funding limit depends on step %d, which is not a read or arithmetic (operation %d)", index, operation)
	}
	operands, err := recipes.Operands(e.recipe, uint(index))
	if err != nil {
		return nil, err
	}
	values := make([]*big.Int, len(operands))
	for i, operand := range operands {
		if values[i], err = e.value(operand, index); err != nil {
			return nil, err
		}
	}
	a, b := values[0], values[1]
	var result *big.Int
	switch operation {
	case recipes.Add:
		result = new(big.Int).Add(a, b)
	case recipes.Sub:
		result = new(big.Int).Sub(a, b)
	case recipes.SaturatingSub:
		if result = new(big.Int).Sub(a, b); result.Sign() < 0 {
			result.SetInt64(0)
		}
	case recipes.Min:
		if result = a; b.Cmp(a) < 0 {
			result = b
		}
	case recipes.Max:
		if result = a; b.Cmp(a) > 0 {
			result = b
		}
	default: // MulDiv
		if values[2].Sign() == 0 {
			return nil, errors.Errorf("step %d divides by zero", index)
		}
		result = new(big.Int).Mul(a, b)
		result.Quo(result, values[2])
	}
	// The executor works in uint256 and reverts outside it.
	if result.Sign() < 0 || result.Cmp(maxUint256) > 0 {
		return nil, errors.Errorf("step %d leaves uint256 (%s)", index, result)
	}
	return result, nil
}

// read runs a recipe query as the executor would: a static call from the executor, taking one word
// of the reply.
func (e *evaluation) read(index uint64) (*big.Int, error) {
	query, err := queryIndex(e.recipe, index)
	if err != nil {
		return nil, err
	}
	decoded, err := queryArguments.Unpack(e.recipe.Queries[query])
	if err != nil {
		return nil, errors.Errorf("decode query %d: %w", query, err)
	}
	target, data, bindings, offset := decoded[0].(common.Address), decoded[1].([]byte), decoded[2].([]*big.Int), decoded[3].(*big.Int)
	if len(bindings) != 0 {
		return nil, errors.Errorf("query %d is bound to runtime values; its result is not known before a run", query)
	}
	reply, err := e.chain.CallContract(e.ctx, ethereum.CallMsg{From: e.executor, To: &target, Data: data}, e.block)
	if err != nil {
		return nil, errors.Errorf("query %d on %s: %w", query, target.Hex(), err)
	}
	if !offset.IsUint64() || offset.Uint64()+32 > uint64(len(reply)) {
		return nil, errors.Errorf("query %d on %s returned %d bytes, short of the word at offset %s", query, target.Hex(), len(reply), offset)
	}
	return new(big.Int).SetBytes(reply[offset.Uint64() : offset.Uint64()+32]), nil
}

// hubLiquidity is the hub asset behind an Aave V4 spoke reserve and what that hub can pay out of it
// at the pinned block, across every spoke.
func (e *evaluation) hubLiquidity(source spokeReserve, token common.Address) (hubAsset, *big.Int, error) {
	reply, err := e.chain.CallContract(e.ctx, ethereum.CallMsg{From: e.executor, To: &source.spoke, Data: aaveV4.PackGetReserve(source.reserveID)}, e.block)
	if err != nil {
		return hubAsset{}, nil, errors.Errorf("reserve %s of Aave V4 spoke %s: %w", source.reserveID, source.spoke.Hex(), err)
	}
	reserve, err := aaveV4.UnpackGetReserve(reply)
	if err != nil {
		return hubAsset{}, nil, errors.Errorf("reserve %s of Aave V4 spoke %s: %w", source.reserveID, source.spoke.Hex(), err)
	}
	underlying, hub, asset := reserve.Arg0, reserve.Arg1, reserve.Arg2
	if underlying != token || hub == (common.Address{}) {
		return hubAsset{}, nil, errors.Errorf("reserve %s of Aave V4 spoke %s holds %s on hub %s, want %s on a set hub", source.reserveID, source.spoke.Hex(), underlying.Hex(), hub.Hex(), token.Hex())
	}
	reply, err = e.chain.CallContract(e.ctx, ethereum.CallMsg{From: e.executor, To: &hub, Data: aaveV4.PackGetAssetLiquidity(new(big.Int).SetUint64(uint64(asset)))}, e.block)
	if err != nil {
		return hubAsset{}, nil, errors.Errorf("liquidity of asset %d on Aave V4 hub %s: %w", asset, hub.Hex(), err)
	}
	liquidity, err := aaveV4.UnpackGetAssetLiquidity(reply)
	if err != nil {
		return hubAsset{}, nil, errors.Errorf("liquidity of asset %d on Aave V4 hub %s: %w", asset, hub.Hex(), err)
	}
	return hubAsset{hub: hub, asset: asset}, liquidity, nil
}
