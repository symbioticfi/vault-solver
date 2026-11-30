package merklerecipe

import (
	"bytes"
	"context"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
)

// ErrNoFunding means the recipe makes no withdrawal towards the balance asked about, so there is
// nothing to simulate: the account's cash is all it has.
var ErrNoFunding = errors.New("recipe has no funding steps for this balance")

// unbounded stands in for the amount wanted, so every source pays all it can. No real amount
// reaches it (3F principals are uint128), and it leaves room for the recipe's own arithmetic.
var unbounded = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1))

// noop replaces a check that does not apply to the probe; nothing may refer to a check's result.
var noop = append([]byte{recipes.Add}, make([]byte, 64)...)

// SimulatedFunding runs the recipe's funding steps, in order and with their real effects, in one
// eth_call at the snapshot's block, and returns account's balance of token afterwards. That is
// what one run can put together: sources that share liquidity pay only what is really there,
// because each limit is read after the withdrawals before it.
//
// The steps run through the SDK's prefix lens, code placed at the executor for the call only, so
// the account sees the executor's own address and still checks every action against tree. The
// probe is the recipe up to its last withdrawal with the amount wanted set out of reach, so the
// shortfalls ask for everything. It is no run of the recipe and supplies no keeper inputs: the
// recipe's checks on its inputs are left out, and a bound on the amount of one run therefore does
// not cap the result. Checks on what the steps did (a withdrawal paid what was asked) still run.
//
// An error means the steps could not be run this way (no code-override support on the RPC, a
// funding step that depends on another keeper input, a withdrawal that reverts at its full limit);
// callers fall back to FundingCapacity.
func SimulatedFunding(ctx context.Context, chain provider.Reader, snapshot recipes.Snapshot, recipe recipes.Recipe, tree *recipes.Tree, token, account common.Address) (*big.Int, error) {
	found, err := scanFunding(recipe, token, account)
	if err != nil {
		return nil, err
	}
	if found.steps == 0 {
		return nil, ErrNoFunding
	}
	probe := recipes.CloneRecipe(recipe)
	probe.Steps = probe.Steps[:found.steps]
	everything := common.BigToHash(unbounded).Bytes()
	for i, step := range probe.Steps {
		if step[0] == recipes.Read || step[0] > recipes.LessOrEqual {
			continue
		}
		operands, err := recipes.Operands(probe, uint(i))
		if err != nil {
			return nil, err
		}
		// Operand n is the nth word of the step's payload.
		for n, operand := range operands {
			if operand.Source != recipes.Input {
				continue
			}
			if step[0] > recipes.MulDiv {
				probe.Steps[i] = bytes.Clone(noop)
				break
			}
			if operand.Value.IsUint64() && found.targets[operand.Value.Uint64()] {
				copy(step[1+32*n:], everything)
			}
		}
	}
	query, err := queryArguments.Pack(token, balanceOfCall(account), []*big.Int{}, new(big.Int))
	if err != nil {
		return nil, errors.Errorf("encode balance query: %w", err)
	}
	probe.Steps = append(probe.Steps, append([]byte{recipes.Read}, common.BigToHash(big.NewInt(int64(len(probe.Queries)))).Bytes()...))
	probe.Queries = append(probe.Queries, query)
	last := uint(len(probe.Steps) - 1)
	values, err := recipes.ResolveValuesWithRuntime(ctx, chain, snapshot, probe, []recipes.Value{{Source: recipes.Result, Value: new(big.Int).SetUint64(uint64(last))}}, recipes.PrefixRuntime{Tree: tree})
	if err != nil {
		return nil, err
	}
	balance, ok := values[last]
	if !ok {
		return nil, errors.New("funding simulation returned no balance")
	}
	return balance, nil
}
