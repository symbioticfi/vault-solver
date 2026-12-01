package merklerecipe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
)

var (
	executor = common.HexToAddress("0x10")
	block    = big.NewInt(77)
	account  = common.HexToAddress("0xacc0")
)

// reads answers each query target with one word, or with a whole reply when it has one, and
// records who asked and at which block.
type reads struct {
	t       *testing.T
	answers map[common.Address]*big.Int
	replies map[common.Address][]byte
	asked   []common.Address
	err     error
}

func (r *reads) CallContract(_ context.Context, msg ethereum.CallMsg, at *big.Int) ([]byte, error) {
	if msg.From != executor || at == nil || at.Cmp(block) != 0 {
		r.t.Errorf("read from %s at %v, want the executor at the pinned block", msg.From.Hex(), at)
	}
	r.asked = append(r.asked, *msg.To)
	if r.err != nil {
		return nil, r.err
	}
	if reply, whole := r.replies[*msg.To]; whole {
		return reply, nil
	}
	answer, known := r.answers[*msg.To]
	if !known {
		return nil, errors.New("unexpected read")
	}
	return common.BigToHash(answer).Bytes(), nil
}

func word(source uint8, value uint64) *big.Int {
	encoded := new(big.Int).Lsh(big.NewInt(int64(source)), 216)
	return encoded.Or(encoded, new(big.Int).SetUint64(value))
}

func result(step uint64) *big.Int { return word(recipes.Result, step) }

var (
	binary  = recipes.Arguments("uint256", "uint256")
	ternary = recipes.Arguments("uint256", "uint256", "uint256")
	manage  = recipes.Arguments("uint256", "bytes32[]", "uint256[][]")
)

func step(t *testing.T, operation uint8, payload []byte, err error) []byte {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return append([]byte{operation}, payload...)
}

func read(t *testing.T, query uint64) []byte {
	t.Helper()
	return step(t, recipes.Read, common.BigToHash(new(big.Int).SetUint64(query)).Bytes(), nil)
}

func arithmetic(t *testing.T, operation uint8, a, b *big.Int) []byte {
	t.Helper()
	payload, err := binary.Pack(a, b)
	return step(t, operation, payload, err)
}

func mulDiv(t *testing.T, a, b, c *big.Int) []byte {
	t.Helper()
	payload, err := ternary.Pack(a, b, c)
	return step(t, recipes.MulDiv, payload, err)
}

// withdrawal is a managed step gated by, and binding, the given amount at calldata offset 36.
func withdrawal(t *testing.T, amount *big.Int) []byte {
	t.Helper()
	bound := new(big.Int).Or(new(big.Int).Lsh(big.NewInt(36), 224), amount)
	payload, err := manage.Pack(amount, [][32]byte{testLeaf(t).Hash}, [][]*big.Int{{bound}})
	return step(t, recipes.Manage, payload, err)
}

// testLeaf is the managed call every withdrawal makes: one free amount word at calldata offset 36.
// It is alone in its tree, so its hash is the root and its proof is empty.
func testLeaf(t *testing.T) recipes.Leaf {
	t.Helper()
	leaf := recipes.Leaf{Target: venueA, Value: new(big.Int), Data: make([]byte, 68), DataMask: append(make([]byte, 36), bytes.Repeat([]byte{0xff}, 32)...)}
	hash, err := recipes.HashLeaf(leaf)
	if err != nil {
		t.Fatal(err)
	}
	leaf.Hash = hash
	return leaf
}

func query(t *testing.T, target common.Address, bindings ...*big.Int) []byte {
	t.Helper()
	if bindings == nil {
		bindings = []*big.Int{}
	}
	// A selector and one argument word, so a binding at offset 4 stays inside the calldata.
	encoded, err := queryArguments.Pack(target, append([]byte{0xd6, 0x71, 0x15, 0x97}, make([]byte, 32)...), bindings, new(big.Int))
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// cashQuery is balanceOf(holder) on token, the read every shortfall subtracts.
func cashQuery(t *testing.T, token, holder common.Address) []byte {
	t.Helper()
	encoded, err := queryArguments.Pack(token, append(bytes.Clone(balanceOfSelector), common.LeftPadBytes(holder.Bytes(), 32)...), []*big.Int{}, new(big.Int))
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

var (
	cashToken = common.HexToAddress("0xca54")
	venueA    = common.HexToAddress("0xa")
	venueB    = common.HexToAddress("0xb")
)

// twoSources tops the balance up from venue A, then venue B, as curator-frontend's fundingSteps
// does: each withdraws min(amount less the live balance, what the venue can pay). limitB is venue
// B's limit expression, built by the case from step 8 on.
func twoSources(t *testing.T, limitB func() ([][]byte, *big.Int)) recipes.Recipe {
	t.Helper()
	steps := [][]byte{
		read(t, 0), // 0: balance
		arithmetic(t, recipes.SaturatingSub, word(recipes.Input, 0), result(0)), // 1: shortfall
		read(t, 1), // 2: venue A can pay
		arithmetic(t, recipes.Min, result(1), result(2)), // 3
		withdrawal(t, result(3)),                         // 4
		read(t, 0),                                       // 5: balance after venue A
		arithmetic(t, recipes.SaturatingSub, word(recipes.Input, 0), result(5)), // 6: still missing
	}
	extra, limit := limitB()
	steps = append(steps, extra...)
	minimum := uint64(len(steps))
	steps = append(steps, arithmetic(t, recipes.Min, limit, result(6)), withdrawal(t, result(minimum)))
	return recipes.Recipe{Queries: [][]byte{cashQuery(t, cashToken, account), query(t, venueA), query(t, venueB)}, Steps: steps}
}

func TestFundingCapacity(t *testing.T) {
	plainB := func() ([][]byte, *big.Int) { return [][]byte{read(t, 2)}, result(7) }
	for _, tc := range []struct {
		name    string
		recipe  func() recipes.Recipe
		answers map[common.Address]*big.Int
		want    int64
		wantErr string
	}{
		{"cash plus both sources", func() recipes.Recipe { return twoSources(t, plainB) },
			map[common.Address]*big.Int{venueA: big.NewInt(700), venueB: big.NewInt(50)}, 1050, ""},
		{"a limit with arithmetic on it", func() recipes.Recipe {
			return twoSources(t, func() ([][]byte, *big.Int) {
				// half of what venue B reports, capped at 20
				return [][]byte{read(t, 2), mulDiv(t, result(7), word(recipes.Literal, 1), word(recipes.Literal, 2)), arithmetic(t, recipes.Min, result(8), word(recipes.Literal, 20))}, result(9)
			})
		}, map[common.Address]*big.Int{venueA: big.NewInt(700), venueB: big.NewInt(50)}, 1020, ""},
		{"the same source twice counts once", func() recipes.Recipe {
			return twoSources(t, func() ([][]byte, *big.Int) { return [][]byte{read(t, 1)}, result(7) })
		}, map[common.Address]*big.Int{venueA: big.NewInt(700)}, 1000, ""},
		{"no funding steps is cash alone", func() recipes.Recipe {
			return recipes.Recipe{Queries: [][]byte{cashQuery(t, cashToken, account)}, Steps: [][]byte{read(t, 0), withdrawal(t, word(recipes.Input, 0))}}
		}, nil, 300, ""},
		{"a limit that scales with a keeper input", func() recipes.Recipe {
			return twoSources(t, func() ([][]byte, *big.Int) {
				return [][]byte{arithmetic(t, recipes.Add, word(recipes.Input, 1), word(recipes.Literal, 1))}, result(7)
			})
		}, map[common.Address]*big.Int{venueA: big.NewInt(700)}, 0, "depends on keeper input 1"},
		{"a query bound at run time", func() recipes.Recipe {
			recipe := twoSources(t, plainB)
			recipe.Queries[2] = query(t, venueB, new(big.Int).Or(new(big.Int).Lsh(big.NewInt(4), 224), word(recipes.Input, 0)))
			return recipe
		}, map[common.Address]*big.Int{venueA: big.NewInt(700)}, 0, "bound to runtime values"},
		{"a source that cannot be read", func() recipes.Recipe { return twoSources(t, plainB) },
			map[common.Address]*big.Int{venueA: big.NewInt(700)}, 0, "query 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain := &reads{t: t, answers: tc.answers}
			got, err := FundingCapacity(t.Context(), chain, executor, block, tc.recipe(), cashToken, account, big.NewInt(300))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to name %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got.Int64() != tc.want {
				t.Fatalf("capacity = %v err %v, want %d", got, err, tc.want)
			}
			for _, target := range chain.asked {
				if target == cashToken {
					t.Fatal("cash was read again; the caller supplies it")
				}
			}
		})
	}
}

// Two Aave V4 spokes each report what their hub can pay. On one hub that is the same liquidity, so
// the pair is worth the hub's liquidity once; on two hubs each counts in full.
func TestFundingCapacityCapsAaveV4SpokesAtTheirHub(t *testing.T) {
	spokeA, spokeB := common.HexToAddress("0x5a"), common.HexToAddress("0x5b")
	hubOne, hubTwo := common.HexToAddress("0x41"), common.HexToAddress("0x42")
	reserve := func(underlying, hub common.Address) []byte {
		reply := append(common.LeftPadBytes(underlying.Bytes(), 32), common.LeftPadBytes(hub.Bytes(), 32)...)
		reply = append(reply, common.BigToHash(big.NewInt(7)).Bytes()...) // the hub's asset ID
		return append(reply, make([]byte, 4*32)...)
	}
	spokeQuery := func(target, spoke common.Address) []byte {
		encoded, err := queryArguments.Pack(target, aaveV4.PackLiquidity(spoke, big.NewInt(3), account), []*big.Int{}, new(big.Int))
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	for _, tc := range []struct {
		name       string
		secondHub  common.Address
		underlying common.Address
		each       int64
		want       int64
		wantErr    string
	}{
		{"one hub", hubOne, cashToken, 100, 400, ""},
		{"one hub, smaller positions", hubOne, cashToken, 60, 400, ""},
		{"two hubs", hubTwo, cashToken, 100, 500, ""},
		{"a reserve of another token", hubOne, venueA, 100, 0, "holds " + venueA.Hex()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recipe := twoSources(t, func() ([][]byte, *big.Int) { return [][]byte{read(t, 2)}, result(7) })
			recipe.Queries[1], recipe.Queries[2] = spokeQuery(venueA, spokeA), spokeQuery(venueB, spokeB)
			chain := &reads{
				t: t,
				answers: map[common.Address]*big.Int{
					venueA: big.NewInt(tc.each), venueB: big.NewInt(tc.each), hubOne: big.NewInt(100), hubTwo: big.NewInt(100),
				},
				replies: map[common.Address][]byte{spokeA: reserve(tc.underlying, hubOne), spokeB: reserve(tc.underlying, tc.secondHub)},
			}
			got, err := FundingCapacity(t.Context(), chain, executor, block, recipe, cashToken, account, big.NewInt(300))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to name %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || got.Int64() != tc.want {
				t.Fatalf("capacity = %v err %v, want %d", got, err, tc.want)
			}
		})
	}
}

// The fund recipe exactly as curator-frontend pull request #781 compiles it: cash, then one Aave
// withdrawal of min(shortfall, what the venue reports).
func TestFundingCapacityOnCompiledRecipe(t *testing.T) {
	raw, err := os.ReadFile("testdata/fund_recipe.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Recipe     hexutil.Bytes `json:"recipe"`
		RecipeHash common.Hash   `json:"recipeHash"`
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	recipe, err := recipes.DecodeRecipe(fixture.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	if hash, err := recipes.HashRecipe(recipe); err != nil || hash != fixture.RecipeHash {
		t.Fatal("fixture recipe does not hash to its commitment", err)
	}
	venueReader := common.HexToAddress("0x8410dfa7815198c01d6e9b011f4e94ede88c02ec")
	chain := &reads{t: t, answers: map[common.Address]*big.Int{venueReader: big.NewInt(4_000_000)}}
	usdc, holder := common.HexToAddress("0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48"), common.HexToAddress("0xbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb")
	got, err := FundingCapacity(t.Context(), chain, executor, block, recipe, usdc, holder, big.NewInt(1_500_000))
	if err != nil || got.Int64() != 5_500_000 {
		t.Fatalf("capacity = %v err %v, want cash 1500000 plus the venue's 4000000", got, err)
	}
	if len(chain.asked) != 1 || chain.asked[0] != venueReader {
		t.Fatalf("reads = %v, want only the venue's limit", chain.asked)
	}
	// The recipe funds USDC for that account only: another token or holder gets cash alone.
	for _, other := range [][2]common.Address{{cashToken, holder}, {usdc, account}} {
		capacity, err := FundingCapacity(t.Context(), chain, executor, block, recipe, other[0], other[1], big.NewInt(1_500_000))
		if err != nil || capacity.Int64() != 1_500_000 {
			t.Fatalf("capacity for %v = %v err %v, want cash alone", other, capacity, err)
		}
	}
	chain.err = errors.New("rpc down")
	if _, err := FundingCapacity(t.Context(), chain, executor, block, recipe, usdc, holder, big.NewInt(1)); err == nil {
		t.Fatal("a failed venue read passed as cash alone")
	}
}

func TestCappedFundingReadsUseUnboundedBalanceForEstimates(t *testing.T) {
	capped := func(venue common.Address, shortfall uint64) []byte {
		bind := new(big.Int).Or(new(big.Int).Lsh(big.NewInt(100), 224), result(shortfall))
		data := append([]byte{0xb5, 0x44, 0xe3, 0xd7}, make([]byte, 128)...)
		query, err := queryArguments.Pack(venue, data, []*big.Int{bind}, new(big.Int))
		if err != nil {
			t.Fatal(err)
		}
		return query
	}
	recipe := recipes.Recipe{
		Queries: [][]byte{
			cashQuery(t, cashToken, account),
			capped(venueA, 1),
			capped(venueB, 5),
		},
		Steps: [][]byte{
			read(t, 0),
			arithmetic(t, recipes.SaturatingSub, word(recipes.Input, 0), result(0)),
			read(t, 1),
			withdrawal(t, result(2)),
			arithmetic(t, recipes.Add, result(0), result(2)),
			arithmetic(t, recipes.SaturatingSub, word(recipes.Input, 0), result(4)),
			read(t, 2),
			mulDiv(t, result(6), word(recipes.Literal, 1), word(recipes.Literal, 1)),
			withdrawal(t, result(7)),
		},
	}
	chain := &reads{t: t, answers: map[common.Address]*big.Int{venueA: big.NewInt(700), venueB: big.NewInt(50)}}
	got, err := FundingCapacity(t.Context(), chain, executor, block, recipe, cashToken, account, big.NewInt(300))
	if err != nil || got.Int64() != 1050 {
		t.Fatalf("capacity = %v, err %v, want 1050", got, err)
	}
	scanned, err := scanFunding(recipe, cashToken, account)
	if err != nil || scanned.steps != 9 || !scanned.targets[0] {
		t.Fatalf("funding prefix = %d, targets = %v, err = %v", scanned.steps, scanned.targets, err)
	}
	for i := 1; i <= 2; i++ {
		original, err := queryArguments.Unpack(recipe.Queries[i])
		if err != nil || len(original[2].([]*big.Int)) != 1 {
			t.Fatalf("simulation lost shortfall binding on query %d: %v", i, err)
		}
		estimate, err := queryArguments.Unpack(scanned.queries[i])
		if err != nil || !bytes.Equal(estimate[1].([]byte)[:4], []byte{0xd6, 0x71, 0x15, 0x97}) {
			t.Fatalf("estimate did not use the uncapped overload for query %d: %v", i, err)
		}
	}
}
