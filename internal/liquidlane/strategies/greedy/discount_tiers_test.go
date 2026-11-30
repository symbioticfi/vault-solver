package greedy

import (
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/strategies"
)

func tierInventory(route liquidlane.Route, id byte, discount int64, bounds liquidlane.OracleRange) liquidlane.Inventory {
	item := liquidlane.DiscountInventory(route, big.NewInt(1_000), nil, common.Hash{31: id}, time.Time{})
	item.DiscountPrecision, item.Discount = 100_000_000, big.NewInt(discount)
	item.Price, item.OracleRange = big.NewInt(1_000_000_000_000_000_000), bounds
	return item
}

func TestTieredQuoteUsesOneDiscountForTheWholeLeg(t *testing.T) {
	route := liquidlane.Route{ID: "connector", TokenInDecimals: 6, TokenOutDecimals: 6}
	type quoteCase struct {
		name              string
		in, out, floor    int64
		wantIn, wantGross int64
		tier              byte
	}
	for _, prices := range []struct {
		discounts [3]int64
		tests     []quoteCase
	}{
		{
			discounts: [3]int64{0, 50_000_000, 10_000_000},
			tests: []quoteCase{
				{"inclusive cutoff", 100, 0, 0, 100, 100, 1},
				{"one unit above", 101, 0, 0, 101, 50, 2},
				{"overlapping output", 0, 70, 0, 70, 70, 1},
				{"floor at lower paying tier", 0, 90, 102, 180, 90, 2},
				{"floor above first two tiers", 0, 90, 205, 205, 184, 3},
			},
		},
		{
			discounts: [3]int64{10_000_000, 0, 20_000_000},
			tests: []quoteCase{
				{"later faster tier requires more input", 0, 89, 0, 99, 89, 1},
				{"payout gap yields surplus", 0, 95, 0, 101, 101, 2},
				{"overlap uses less input", 0, 199, 0, 199, 199, 2},
				{"payout beyond middle cap", 0, 201, 0, 252, 201, 3},
			},
		},
	} {
		var candidates []liquidlane.QuoteCandidate
		for i, bounds := range []liquidlane.OracleRange{
			{Max: big.NewInt(101)},
			{Min: big.NewInt(101), Max: big.NewInt(201)},
			{Min: big.NewInt(201)},
		} {
			item := tierInventory(route, byte(i+1), prices.discounts[i], bounds)
			c := NewQuoteCandidate(item, item.MaxAssets)
			if c == nil {
				t.Fatalf("tier %d did not price", i+1)
			}
			candidates = append(candidates, *c)
		}
		for _, tc := range prices.tests {
			t.Run(tc.name, func(t *testing.T) {
				task := strategies.QuoteTask{Candidates: candidates, MaxRoutes: 1}
				if tc.in > 0 {
					task.ExactInput = big.NewInt(tc.in)
				} else {
					task.ExactOutput = big.NewInt(tc.out)
					task.MinInput = big.NewInt(tc.floor)
				}
				quote, err := SolveQuote(task)
				if err != nil || quote == nil || len(quote.Allocations) != 1 {
					t.Fatalf("quote = %+v, err = %v", quote, err)
				}
				selected := quote.Allocations[0].Candidate.DiscountID
				if quote.AmountIn.Int64() != tc.wantIn || quote.GrossAmountOut.Int64() != tc.wantGross || *selected != (common.Hash{31: tc.tier}) {
					t.Fatalf("input %s, gross %s, tier %d; want %d, %d, %d", quote.AmountIn, quote.GrossAmountOut, selected[31], tc.wantIn, tc.wantGross, tc.tier)
				}
			})
		}
	}
}

func TestTiersSharePhysicalRouteAndFundingCapacity(t *testing.T) {
	a := liquidlane.Route{ID: "a", CapacityID: "shared"}
	b := liquidlane.Route{ID: "b", CapacityID: "shared"}
	inventory := []liquidlane.Inventory{
		tierInventory(a, 1, 0, liquidlane.OracleRange{Max: big.NewInt(61)}),
		tierInventory(a, 2, 25_000_000, liquidlane.OracleRange{Min: big.NewInt(61)}),
		tierInventory(b, 3, 0, liquidlane.OracleRange{}),
	}
	for i := range inventory {
		inventory[i].MaxAssets = big.NewInt(150)
	}
	var candidates []liquidlane.QuoteCandidate
	for _, item := range AllocateInventoryCapacity(inventory, nil, 0) {
		if item.MaxAssets.Int64() != 75 {
			t.Fatalf("candidate capacity = %s, want 75", item.MaxAssets)
		}
		candidates = append(candidates, *NewQuoteCandidate(item, item.MaxAssets))
	}
	quote, err := SolveQuote(strategies.QuoteTask{
		ExactInput: big.NewInt(155), Candidates: candidates, MaxRoutes: 3,
	})
	if err != nil || quote == nil || len(quote.Allocations) != 2 || quote.GrossAmountOut.Int64() != 135 {
		t.Fatalf("quote = %+v, err %v; want 135 output across two physical routes", quote, err)
	}
	if got := quote.Allocations[1]; *got.Candidate.DiscountID != (common.Hash{31: 2}) || got.AmountIn.Int64() != 80 {
		t.Fatalf("second allocation = %+v, want 80 on tier 2", got)
	}
	quote, err = SolveQuote(strategies.QuoteTask{
		ExactInput: big.NewInt(200), Candidates: candidates, MaxRoutes: 3,
	})
	if err != nil || quote != nil {
		t.Fatalf("quote = %+v, err %v; shared capacity cannot cover 200 input", quote, err)
	}
}

func TestOracleTierConversionHonorsGrossValueSkippedByRounding(t *testing.T) {
	route := liquidlane.Route{ID: "connector", TokenInDecimals: 0, TokenOutDecimals: 2}
	// Every input unit buys 200 gross output units, so 201 is never attained.
	item := tierInventory(route, 1, 50_000_000, liquidlane.OracleRange{Min: big.NewInt(201), Max: big.NewInt(601)})
	item.Price = big.NewInt(2_000_000_000_000_000_000)
	candidate := NewQuoteCandidate(item, item.MaxAssets)
	if candidate == nil || candidate.MinAmountIn.Int64() != 2 || candidate.MaxAmountIn.Int64() != 3 {
		t.Fatalf("candidate = %+v, want input interval [2,3]", candidate)
	}
}

func TestExactOutputFinalSlotUsesCoveringRoute(t *testing.T) {
	quote, err := SolveQuote(strategies.QuoteTask{
		ExactOutput: big.NewInt(300), MaxRoutes: 2,
		Candidates: []liquidlane.QuoteCandidate{
			candidate("starter", "starter", 200, 50),
			candidate("narrow", "narrow", 120, 100),
			candidate("covering", "covering", 50, 1_000),
		},
	})
	if err != nil || quote == nil || len(quote.Allocations) != 2 ||
		quote.Allocations[1].Candidate.ID != "covering" || quote.AmountIn.Int64() != 450 {
		t.Fatalf("quote = %+v, err %v; want full output using the covering route in the final slot", quote, err)
	}
}

func TestExactInputResizesEarlierLegForAnotherRoutesMinimum(t *testing.T) {
	a := liquidlane.Route{ID: "connector-a", TokenInDecimals: 6, TokenOutDecimals: 6}
	b := liquidlane.Route{ID: "connector-b", TokenInDecimals: 6, TokenOutDecimals: 6}
	flat := tierInventory(a, 1, 0, liquidlane.OracleRange{})
	flat.MaxAssets = big.NewInt(70_000_000_000)
	// Only B's second tier is live. Its first tier's signed discount is below the
	// connector's current minimum and was excluded during inventory discovery.
	aboveCutoff := tierInventory(b, 2, 2_000_000, liquidlane.OracleRange{Min: big.NewInt(25_000_000_001)})
	aboveCutoff.MaxAssets = big.NewInt(70_000_000_000)
	candidates := []liquidlane.QuoteCandidate{
		*NewQuoteCandidate(flat, flat.MaxAssets),
		*NewQuoteCandidate(aboveCutoff, aboveCutoff.MaxAssets),
	}
	quote, err := SolveQuote(strategies.QuoteTask{
		ExactInput: big.NewInt(90_000_000_000), Candidates: candidates, MaxRoutes: 2,
	})
	if err != nil || quote == nil || len(quote.Allocations) != 2 {
		t.Fatalf("90,000 input quote = %+v, err %v; want feasible split", quote, err)
	}
	first, second := quote.Allocations[0], quote.Allocations[1]
	if first.Candidate.Route.ID != a.ID || first.AmountIn.Int64() != 64_999_999_999 ||
		second.Candidate.Route.ID != b.ID || second.AmountIn.Int64() != 25_000_000_001 ||
		quote.GrossAmountOut.Int64() != 89_499_999_999 {
		t.Fatalf("allocations = %+v; gross %s", quote.Allocations, quote.GrossAmountOut)
	}

	// A wider alternative on A is unusable with B. The solver can move to A's
	// smaller interval but can never use both alternatives in the same split.
	wider := tierInventory(a, 3, 0, liquidlane.OracleRange{Min: big.NewInt(70_000_000_001)})
	wider.MaxAssets = big.NewInt(80_000_000_000)
	candidates = append([]liquidlane.QuoteCandidate{*NewQuoteCandidate(wider, wider.MaxAssets)}, candidates...)
	task := strategies.QuoteTask{
		ExactInput: big.NewInt(90_000_000_000), Candidates: candidates, MaxRoutes: 2,
	}
	quote, err = SolveQuote(task)
	if err != nil || quote == nil || len(quote.Allocations) != 2 ||
		quote.Allocations[0].Candidate.ID != first.Candidate.ID || quote.Allocations[1].Candidate.ID != second.Candidate.ID {
		t.Fatalf("quote with wider alternative = %+v, err %v; want the same two routes", quote, err)
	}
	task.MaxRoutes = 1
	quote, err = SolveQuote(task)
	if err != nil || quote != nil {
		t.Fatalf("single-route quote = %+v, err %v; want decline", quote, err)
	}
}
