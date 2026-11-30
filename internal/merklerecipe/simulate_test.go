package merklerecipe

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
)

var (
	lensCall    = recipes.Arguments("address", "bytes[]", "bytes[]", "uint256[]", "bool[]", "bytes[]", "bytes[]", "uint256[]")
	lensResults = recipes.Arguments("uint256[]")
	caller      = common.HexToAddress("0xca11")
)

// lens stands in for the RPC: it records the one code-override call and answers with reply.
type lens struct {
	reads

	msg   ethereum.CallMsg
	at    *big.Int
	code  []byte
	reply func(steps [][]byte) []*big.Int
}

func (l *lens) CallContractWithCode(_ context.Context, msg ethereum.CallMsg, at *big.Int, code []byte) ([]byte, error) {
	l.msg, l.at, l.code = msg, at, code
	decoded, err := lensCall.Unpack(msg.Data[4:])
	if err != nil {
		return nil, err
	}
	return lensResults.Pack(l.reply(decoded[2].([][]byte)))
}

func TestSimulatedFunding(t *testing.T) {
	// Venue B's limit read, then the recipe's own checks on its inputs: a bound on the amount of
	// one run, and one on an input the funding steps never use.
	recipe := twoSources(t, func() ([][]byte, *big.Int) {
		return [][]byte{
			read(t, 2),
			arithmetic(t, recipes.LessOrEqual, word(recipes.Input, 0), word(recipes.Literal, 5)),
			arithmetic(t, recipes.LessOrEqual, word(recipes.Literal, 1), word(recipes.Input, 3)),
		}, result(7)
	})
	// What follows the last withdrawal must not run: it fails here.
	recipe.Steps = append(recipe.Steps, arithmetic(t, recipes.LessOrEqual, word(recipes.Literal, 1), word(recipes.Literal, 0)))
	leaf := testLeaf(t)
	tree := &recipes.Tree{Root: leaf.Hash, Leaves: []recipes.Leaf{leaf}}
	snapshot := recipes.Snapshot{BlockNumber: block.Uint64(), Executor: executor, Account: account, Caller: caller, Root: leaf.Hash}
	var probe [][]byte
	chain := &lens{reads: reads{t: t}, reply: func(steps [][]byte) []*big.Int {
		probe = steps
		values := make([]*big.Int, len(steps))
		for i := range values {
			values[i] = new(big.Int)
		}
		values[len(steps)-1] = big.NewInt(1234)
		return values
	}}
	got, err := SimulatedFunding(t.Context(), chain, snapshot, recipe, tree, cashToken, account)
	if err != nil || got.Int64() != 1234 {
		t.Fatalf("balance = %v err %v, want the lens's 1234", got, err)
	}
	if chain.msg.From != caller || *chain.msg.To != executor || chain.at.Cmp(block) != 0 || len(chain.code) == 0 {
		t.Fatalf("call from %s to %s at %v with %d bytes of code, want the caller at the executor at the pinned block with the lens", chain.msg.From.Hex(), chain.msg.To.Hex(), chain.at, len(chain.code))
	}
	// Steps 0..11 reach the second withdrawal; the balance read is appended; the failing step is gone.
	if len(probe) != 13 || probe[12][0] != recipes.Read {
		t.Fatalf("probe has %d steps ending in operation %d, want 13 ending in a read", len(probe), probe[len(probe)-1][0])
	}
	everything := common.BigToHash(unbounded).Bytes()
	for _, shortfall := range []int{1, 6} {
		if probe[shortfall][0] != recipes.SaturatingSub || !bytes.Equal(probe[shortfall][1:33], everything) {
			t.Fatalf("step %d = %x, want a shortfall measured against the unbounded amount", shortfall, probe[shortfall])
		}
	}
	for _, check := range []int{8, 9} {
		if !bytes.Equal(probe[check], noop) {
			t.Fatalf("step %d = %x, want the check on a keeper input left out", check, probe[check])
		}
	}
	if !bytes.Equal(recipe.Steps[1][1:33], common.BigToHash(word(recipes.Input, 0)).Bytes()) {
		t.Fatal("the committed recipe was changed")
	}
}

func TestSimulatedFundingUnavailable(t *testing.T) {
	leaf := testLeaf(t)
	tree := &recipes.Tree{Root: leaf.Hash, Leaves: []recipes.Leaf{leaf}}
	snapshot := recipes.Snapshot{BlockNumber: block.Uint64(), Executor: executor, Account: account, Caller: caller, Root: leaf.Hash}
	plain := func() ([][]byte, *big.Int) { return [][]byte{read(t, 2)}, result(7) }

	noFunding := recipes.Recipe{Queries: [][]byte{cashQuery(t, cashToken, account)}, Steps: [][]byte{read(t, 0), withdrawal(t, word(recipes.Input, 0))}}
	if _, err := SimulatedFunding(t.Context(), &lens{reads: reads{t: t}}, snapshot, noFunding, tree, cashToken, account); !errors.Is(err, ErrNoFunding) {
		t.Fatalf("err = %v, want ErrNoFunding", err)
	}
	for name, tc := range map[string]struct {
		tree *recipes.Tree
		want string
	}{
		"an RPC without code overrides": {tree, "code-override"},
		"a tree missing the leaf":       {&recipes.Tree{Root: leaf.Hash}, "absent from permission tree"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := SimulatedFunding(t.Context(), &reads{t: t}, snapshot, twoSources(t, plain), tc.tree, cashToken, account)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to name %q", err, tc.want)
			}
		})
	}
}
