package connector

import (
	"bytes"
	"context"
	"math/big"
	"strings"
	"testing"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/connector/connectortest"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
)

var outerSelector = [4]byte{0xaa, 0xbb, 0xcc, 0xdd}

func testWorkflow(t *testing.T) (*Workflow, connectortest.Fixture) {
	t.Helper()
	return testWorkflowWithDiscount(t, connectortest.DiscountFixture())
}

func testWorkflowWithDiscount(t *testing.T, resolved *discounts.Resolved) (*Workflow, connectortest.Fixture) {
	t.Helper()
	terms, err := ParseDiscount(resolved, *connectortest.DiscountID(), vlt, tIn)
	if err != nil {
		t.Fatal(err)
	}
	filler := common.HexToAddress("0x10")
	f := connectortest.NewFixture(t, terms.Swap, terms.Signature, common.HexToAddress("0x43"), filler, outerSelector)
	return &Workflow{Chain: f.Chain, ChainID: big.NewInt(1), Source: f.Permissions, Filler: filler, Signer: f.Chain.Signer}, f
}

func testRequest() Request {
	return Request{
		Venue: vlt, Executor: common.HexToAddress("0x43"), DiscountID: *connectortest.DiscountID(), MaxAssets: big.NewInt(900),
		TokenIn: tIn, AmountIn: big.NewInt(123), TokenOut: tOut,
	}
}

func resolveFixture(context.Context, string, string) (*discounts.Resolved, error) {
	return connectortest.DiscountFixture(), nil
}

func recipeInputs(t *testing.T, calldata []byte) []*big.Int {
	t.Helper()
	values, err := recipeBinding.GetABI().Methods["execute"].Inputs.Unpack(calldata[4:])
	if err != nil {
		t.Fatal(err)
	}
	return values[2].([]*big.Int)
}

func TestPrepareTakesConnectorPayment(t *testing.T) {
	for _, tc := range []struct {
		name      string
		gross     *big.Int
		remaining int64
		maxAssets int64
		want      int64
		wantErr   string
	}{
		// The fixture discount is 2%: 500 * (1e8 - 2e6) / 1e8.
		{name: "discounted oracle amount", gross: big.NewInt(500), remaining: 900, maxAssets: 900, want: 490},
		{name: "floored like the contract", gross: big.NewInt(101), remaining: 900, maxAssets: 900, want: 98},
		{name: "oracle unreadable", remaining: 900, maxAssets: 900, wantErr: "getAmountOut"},
		{name: "pays nothing", gross: big.NewInt(1), remaining: 900, maxAssets: 900, wantErr: "pays nothing"},
		{name: "above policy budget", gross: big.NewInt(500), remaining: 489, maxAssets: 900, wantErr: "remainingAssets 489 below required output 490"},
		{name: "above advertised capacity", gross: big.NewInt(500), remaining: 900, maxAssets: 489, wantErr: "maxAssets 489 below required output 490"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, f := testWorkflow(t)
			f.Chain.AmountOut, f.Chain.Remaining = tc.gross, big.NewInt(tc.remaining)
			request := testRequest()
			request.MaxAssets = big.NewInt(tc.maxAssets)
			legs, err := w.PrepareLegs(t.Context(), []Request{request}, resolveFixture)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %s", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if inputs := recipeInputs(t, legs[0].Call.Data); legs[0].AmountOut.Int64() != tc.want || inputs[1].Int64() != tc.want {
				t.Fatalf("payment = %s, recipe input = %s, want %d", legs[0].AmountOut, inputs[1], tc.want)
			}
		})
	}
}

type settlementCashReader struct {
	*connectortest.Chain

	cash int64
}

func (r settlementCashReader) CallContract(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
	if msg.To != nil && *msg.To == tOut && bytes.Equal(msg.Data, tokenBinding.PackBalanceOf(r.ConnectorAccount)) {
		return tokenBinding.GetABI().Methods["balanceOf"].Outputs.Pack(big.NewInt(r.cash))
	}
	return r.Chain.CallContract(ctx, msg, block)
}

func TestSettlementCompactsWhenCashCoversPayment(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cash      int64
		reject    bool
		wantSlots []bool // optional payload empty on each outer simulation
	}{
		{name: "cash equals payout", cash: 490, wantSlots: []bool{true}},
		{name: "cash short by one", cash: 489, wantSlots: []bool{false}},
		{name: "outer rejection retries full", cash: 490, reject: true, wantSlots: []bool{true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, f := testWorkflow(t)
			f.Chain.AmountOut = big.NewInt(500)
			w.Chain = settlementCashReader{Chain: f.Chain, cash: tc.cash}
			typ := func(name string) abi.Type { return connectortest.DeltaType(t, name) }
			manage := abi.Arguments{{Type: typ("uint256")}, {Type: typ("bytes32[]")}, {Type: typ("uint256[][]")}}
			binding := new(big.Int).Or(new(big.Int).Lsh(big.NewInt(36), 224), connectortest.DeltaOperand(recipes.Input, 1))
			args, err := manage.Pack(connectortest.DeltaOperand(recipes.Result, 4), []common.Hash{f.Chain.ApprovalHash}, [][]*big.Int{{binding}})
			if err != nil {
				t.Fatal(err)
			}
			// Keep the original approval, reads and signed swap. Add a disabled Manage
			// before the swap so the assembled proof and payload can be omitted.
			read := connectortest.DeltaOperand(recipes.Result, 1)
			steps := append([][]byte(nil), f.Recipe.Steps[:4]...)
			f.Chain.Recipe.Steps = append(steps, connectortest.DeltaBinary(t, recipes.Sub, read, read), append([]byte{recipes.Manage}, args...), f.Recipe.Steps[4])
			f.Chain.RecipeHash, err = recipes.HashRecipe(f.Chain.Recipe)
			if err != nil {
				t.Fatal(err)
			}
			resolved := 0
			legs, err := w.PrepareLegs(t.Context(), []Request{testRequest()}, func(ctx context.Context, id, executor string) (*discounts.Resolved, error) {
				resolved++
				return resolveFixture(ctx, id, executor)
			})
			if err != nil {
				t.Fatal(err)
			}
			index := 0
			data, err := BuildSettlement(t.Context(), legs, func(legs []Prepared) ([]byte, error) {
				values, err := recipeBinding.GetABI().Methods["execute"].Inputs.Unpack(legs[0].Call.Data[4:])
				if err != nil {
					t.Fatal(err)
				}
				slots := values[3].([][]byte)
				if index >= len(tc.wantSlots) || len(slots) != 3 || len(slots[0]) == 0 || (len(slots[1]) == 0) != tc.wantSlots[index] || len(slots[2]) == 0 {
					t.Fatalf("unexpected approval, funding or swap payload on simulation %d, %d slots", index, len(slots))
				}
				f.Chain.OuterErr = nil
				if index == 0 && tc.reject {
					f.Chain.OuterErr = connectortest.Revert("CheckFailed()")
				}
				index++
				outer := append(outerSelector[:], legs[0].Call.Data...)
				return outer, w.Validate(t.Context(), outer, legs...)
			})
			if err != nil || resolved != 1 || f.Chain.OuterCalls != len(tc.wantSlots) || !bytes.Equal(data, f.Chain.OuterData) {
				t.Fatalf("admission diverged from outer simulation: err=%v fetches=%d simulations=%d", err, resolved, f.Chain.OuterCalls)
			}
		})
	}
}

func TestPrepareEnforcesTierAtActualLegAmount(t *testing.T) {
	for _, tc := range []struct {
		name, wantErr                    string
		tier                             byte
		minimum, maximum, oracle, payout int64
		omitHash, wrongHash              bool
	}{
		{name: "last unit of first tier", tier: 1, maximum: 500, oracle: 499, payout: 489},
		{name: "first tier above cutoff", tier: 1, maximum: 500, oracle: 500, wantErr: "outside signed discount range"},
		{name: "first unit of middle tier", tier: 2, minimum: 500, maximum: 600, oracle: 500, payout: 490},
		{name: "middle tier below cutoff", tier: 2, minimum: 500, maximum: 600, oracle: 499, wantErr: "outside signed discount range"},
		{name: "first unit of final tier", tier: 3, minimum: 600, oracle: 600, payout: 588},
		{name: "middle tier missing maximum", tier: 2, minimum: 500, oracle: 501, wantErr: "unexpected gross bounds"},
		{name: "older backend omits scope", tier: 2, oracle: 500, omitHash: true, wantErr: "does not match active recipe"},
		{name: "stale recipe", tier: 2, minimum: 500, maximum: 600, oracle: 500, wrongHash: true, wantErr: "does not match active recipe"},
		{name: "invalid tier", tier: 4, oracle: 901, wantErr: "invalid signed discount tier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolved := connectortest.DiscountFixture()
			header := []byte{'L', 'L', 'T', 'R', 0, 3, 0, tc.tier}
			resolved.Discount.Nonce = new(big.Int).Lsh(new(big.Int).SetBytes(header), 192).String()
			w, f := testWorkflowWithDiscount(t, resolved)
			request := testRequest()
			f.Chain.AmountOutFor = func(amount *big.Int) *big.Int {
				if amount.Cmp(request.AmountIn) != 0 {
					t.Fatalf("oracle prices input %s, want actual leg %s", amount, request.AmountIn)
				}
				return big.NewInt(tc.oracle)
			}
			bounds := liquidlane.OracleRange{}
			if tc.minimum > 0 {
				bounds.Min = big.NewInt(tc.minimum)
			}
			if tc.maximum > 0 {
				bounds.Max = big.NewInt(tc.maximum)
			}
			resolved.OracleRange = bounds
			if !tc.omitHash {
				resolved.RecipeHash = f.Chain.RecipeHash
			}
			if tc.wrongHash {
				resolved.RecipeHash = common.Hash{1}
			}
			legs, err := w.PrepareLegs(t.Context(), []Request{request}, func(_ context.Context, id, executor string) (*discounts.Resolved, error) {
				if id != request.DiscountID.Hex() || executor != request.Executor.Hex() {
					t.Fatalf("resolve id %s and executor %s do not match request %+v", id, executor, request)
				}
				return resolved, nil
			})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if inputs := recipeInputs(t, legs[0].Call.Data); legs[0].AmountOut.Int64() != tc.payout || inputs[1].Int64() != tc.payout {
				t.Fatalf("payment = %s, recipe input = %s, want %d", legs[0].AmountOut, inputs[1], tc.payout)
			}
		})
	}
}
