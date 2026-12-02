package greedy

import (
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/vault-solver/internal/liquidlane/strategies"
)

func TestSolveQuoteRejectsOrAbsorbsUncoveredInput(t *testing.T) {
	candidates := []Candidate{candidate("only", "route", 100, 60)}
	var declineReason string
	strict, err := SolveQuote(strategies.QuoteTask{
		ExactInput: big.NewInt(100), Candidates: candidates, MaxRoutes: 1,
		Trace: func(_ string, fields ...any) {
			declineReason, _ = fields[1].(string)
		},
	})
	if err != nil || strict != nil {
		t.Fatalf("strict = %+v, err %v", strict, err)
	}
	if declineReason != insufficientCapacityReason {
		t.Fatalf("decline reason = %q", declineReason)
	}
	absorbed, err := SolveQuote(strategies.QuoteTask{
		ExactInput: big.NewInt(100), Candidates: candidates, MaxRoutes: 1,
		InputPolicy: strategies.AbsorbUncoveredInput,
	})
	if err != nil || absorbed == nil || absorbed.AmountOut.Int64() != 60 ||
		len(absorbed.Allocations) != 1 || absorbed.Allocations[0].AmountIn.Int64() != 100 {
		t.Fatalf("absorbed = %+v, err %v", absorbed, err)
	}
}

func TestSolveQuoteStrictUsesRouteThatCanCoverLastSlot(t *testing.T) {
	narrow := candidate("narrow", "route-1", 200, 60)
	wide := candidate("wide", "route-2", 100, 100)
	quote, err := SolveQuote(strategies.QuoteTask{
		ExactInput: big.NewInt(100), Candidates: []Candidate{narrow, wide}, MaxRoutes: 1,
		InputPolicy: strategies.RejectUncoveredInput,
	})
	if err != nil || quote == nil || len(quote.Allocations) != 1 ||
		quote.Allocations[0].Candidate.ID != "wide" {
		t.Fatalf("quote = %+v, err %v; want the route that covers the full input", quote, err)
	}
}

func TestSolveQuoteAppliesBufferAndFindsExactOutputInput(t *testing.T) {
	candidates := []Candidate{candidate("only", "route", 100, 1_000)}
	exactInput, err := SolveQuote(strategies.QuoteTask{
		ExactInput: big.NewInt(1_000), Candidates: candidates, MaxRoutes: 1,
		OutputBufferBps: 200,
	})
	if err != nil || exactInput == nil || exactInput.GrossAmountOut.Int64() != 1_000 ||
		exactInput.GasCost.Sign() != 0 || exactInput.AmountOut.Int64() != 980 {
		t.Fatalf("exact input = %+v, err %v", exactInput, err)
	}
	exactOutput, err := SolveQuote(strategies.QuoteTask{
		ExactOutput: big.NewInt(980), Candidates: candidates, MaxRoutes: 1,
		OutputBufferBps: 200,
	})
	if err != nil || exactOutput == nil || exactOutput.AmountIn.Int64() != 1_000 ||
		exactOutput.AmountOut.Int64() != 980 {
		t.Fatalf("exact output = %+v, err %v", exactOutput, err)
	}
}

func TestQuoteOwnsAllocationAmounts(t *testing.T) {
	for _, mode := range []string{"exact-input", "exact-output"} {
		t.Run(mode, func(t *testing.T) {
			// The interleaved alternative must neither replace the second route
			// in the input slice nor change its own max input while grouping.
			first := candidate("first", "a", 100, 80)
			second := candidate("second", "b", 100, 80)
			alternate := candidate("alternate", "a", 70, 81)
			candidates := []Candidate{first, second, alternate}
			amount := big.NewInt(100)
			task := strategies.QuoteTask{Candidates: candidates, MaxRoutes: 2}
			if mode == "exact-input" {
				task.ExactInput = amount
			} else {
				task.ExactOutput = amount
			}
			quote, err := SolveQuote(task)
			if err != nil || quote == nil || len(quote.Allocations) != 2 {
				t.Fatalf("quote = %+v, err %v; want a split across both routes", quote, err)
			}
			quote.Allocations[0].AmountIn.SetInt64(0)
			quote.Allocations[0].AmountOut.SetInt64(0)
			if quote.AmountIn.Int64() != 100 || quote.AmountOut.Int64() != 100 || quote.GrossAmountOut.Int64() != 100 ||
				quote.Allocations[1].AmountIn.Int64() != 20 || quote.Allocations[1].AmountOut.Int64() != 20 {
				t.Fatalf("mutating the first leg changed other amounts: %+v", quote)
			}
			quote.AmountIn.SetInt64(0)
			quote.AmountOut.SetInt64(0)
			if amount.Int64() != 100 || candidates[1].ID != second.ID || first.MaxAmountIn.Int64() != 80 ||
				first.MaxAmountOut.Int64() != 160 || alternate.MaxAmountIn.Int64() != 81 {
				t.Fatal("pricing or mutating the quote changed the input book or requested amount")
			}
		})
	}
}

func TestSolveQuoteExactOutputKeepsRoundingSurplus(t *testing.T) {
	discountID := common.HexToHash("0x01")
	private := candidate("private", "route", 120, 100)
	private.DiscountID = &discountID
	direct := candidate("direct", "route", 100, 1_000)

	quote, err := SolveQuote(strategies.QuoteTask{
		ExactOutput: big.NewInt(119), Candidates: []Candidate{private, direct}, MaxRoutes: 1,
	})
	if err != nil || quote == nil || quote.AmountIn.Int64() != 100 || quote.AmountOut.Int64() != 119 ||
		len(quote.Allocations) != 1 || quote.Allocations[0].AmountOut.Int64() != 120 {
		t.Fatalf("quote = %+v, err %v; want input 100, user output 119, gross output 120", quote, err)
	}
}

func TestSolveQuoteExactOutputDoesNotDeclineAtWiderWorseAlternative(t *testing.T) {
	discountID := common.HexToHash("0x01")
	private := candidate("private", "route", 200, 100)
	private.DiscountID = &discountID
	direct := candidate("direct", "route", 10, 1_000)

	quote, err := SolveQuote(strategies.QuoteTask{
		ExactOutput: big.NewInt(150), Candidates: []Candidate{private, direct}, MaxRoutes: 1,
	})
	if err != nil || quote == nil || quote.AmountIn.Int64() != 75 || quote.AmountOut.Int64() != 150 {
		t.Fatalf("quote = %+v, err %v; want the narrow private alternative", quote, err)
	}
}

func TestSolveQuoteExactOutputUsesWiderAlternativeWhenPrivateCannotCover(t *testing.T) {
	discountID := common.HexToHash("0x01")
	private := candidate("private", "route", 200, 100)
	private.DiscountID = &discountID
	direct := candidate("direct", "route", 100, 1_000)

	quote, err := SolveQuote(strategies.QuoteTask{
		ExactOutput: big.NewInt(250), Candidates: []Candidate{private, direct}, MaxRoutes: 1,
	})
	if err != nil || quote == nil || quote.AmountIn.Int64() != 250 ||
		len(quote.Allocations) != 1 || quote.Allocations[0].Candidate.ID != "direct" {
		t.Fatalf("quote = %+v, err %v; want wider direct alternative", quote, err)
	}
}

func TestSolveQuoteExactInputUsesWiderPrivateAlternative(t *testing.T) {
	narrowDiscountID := common.HexToHash("0x01")
	wideDiscountID := common.HexToHash("0x02")
	narrow := candidate("narrow-private", "route", 200, 40)
	narrow.DiscountID = &narrowDiscountID
	wide := candidate("wide-private", "route", 100, 100)
	wide.DiscountID = &wideDiscountID

	quote, err := SolveQuote(strategies.QuoteTask{
		ExactInput: big.NewInt(100), Candidates: []Candidate{narrow, wide}, MaxRoutes: 1,
		InputPolicy: strategies.RejectUncoveredInput,
	})
	if err != nil || quote == nil || len(quote.Allocations) != 1 ||
		quote.Allocations[0].Candidate.ID != "wide-private" ||
		quote.AmountOut.Int64() != 100 {
		t.Fatalf("quote = %+v, err %v; want the wider private alternative", quote, err)
	}
}

func TestSolveQuoteExactOutputUsesNarrowPrivateAfterAnotherRoute(t *testing.T) {
	discountID := common.HexToHash("0x01")
	private := candidate("private", "route-1", 200, 100)
	private.DiscountID = &discountID
	direct := candidate("direct", "route-1", 100, 1_000)
	second := candidate("second", "route-2", 150, 100)

	quote, err := SolveQuote(strategies.QuoteTask{
		ExactOutput: big.NewInt(250), Candidates: []Candidate{private, direct, second}, MaxRoutes: 2,
	})
	if err != nil || quote == nil || quote.AmountIn.Int64() != 150 || len(quote.Allocations) != 2 ||
		quote.Allocations[0].Candidate.ID != "second" || quote.Allocations[1].Candidate.ID != "private" {
		t.Fatalf("quote = %+v, err %v; want second route then narrow private alternative", quote, err)
	}
}

func TestSolveQuoteExactOutputCanUseMinimumInputAsSurplus(t *testing.T) {
	quote, err := SolveQuote(strategies.QuoteTask{
		ExactOutput: big.NewInt(100), MinInput: big.NewInt(80),
		Candidates: []Candidate{candidate("only", "route", 200, 100)}, MaxRoutes: 1,
	})
	if err != nil || quote == nil || quote.AmountIn.Int64() != 80 || quote.AmountOut.Int64() != 100 ||
		len(quote.Allocations) != 1 || quote.Allocations[0].AmountOut.Int64() != 160 {
		t.Fatalf("quote = %+v, err %v; want minimum input with gross surplus", quote, err)
	}
}

func TestSolveQuoteRejectsAmbiguousExactOutputPolicy(t *testing.T) {
	_, err := SolveQuote(strategies.QuoteTask{
		ExactOutput: big.NewInt(1), Candidates: []Candidate{candidate("only", "route", 100, 1)},
		MaxRoutes: 1, InputPolicy: strategies.AbsorbUncoveredInput,
	})
	if err == nil {
		t.Fatal("expected exact-output policy error")
	}
}

func FuzzSolveQuoteExactOutputFindsNoMoreInputThanExactInput(f *testing.F) {
	f.Add(uint32(1_000), uint16(125), uint16(200))
	f.Fuzz(func(t *testing.T, rawAmount uint32, rawRate, rawBuffer uint16) {
		amount := int64(rawAmount%1_000_000 + 1)
		rate := int64(rawRate%200 + 1)
		buffer := int(rawBuffer % 1_000)
		candidates := []Candidate{candidate("only", "route", rate, amount)}
		exactInput, err := SolveQuote(strategies.QuoteTask{
			ExactInput: big.NewInt(amount), Candidates: candidates, MaxRoutes: 1,
			OutputBufferBps: buffer,
		})
		if err != nil {
			t.Fatal(err)
		}
		if exactInput == nil {
			return
		}
		exactOutput, err := SolveQuote(strategies.QuoteTask{
			ExactOutput: exactInput.AmountOut, Candidates: candidates, MaxRoutes: 1,
			OutputBufferBps: buffer,
		})
		if err != nil || exactOutput == nil {
			t.Fatalf("exact output = %+v, err %v", exactOutput, err)
		}
		if exactOutput.AmountIn.Cmp(exactInput.AmountIn) > 0 ||
			exactOutput.AmountOut.Cmp(exactInput.AmountOut) != 0 {
			t.Fatalf("exact input = %+v, exact output = %+v", exactInput, exactOutput)
		}
	})
}

func TestSolveQuoteNeverAbsorbsInputIntoDiscount(t *testing.T) {
	discountID := common.HexToHash("0x01")
	for _, tc := range []struct {
		name      string
		discount  bool
		wantQuote bool
	}{
		{"direct cap", false, true}, {"discount has no cap", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := candidate("only", "route", 100, 60)
			if tc.discount {
				c.DiscountID = &discountID
			}
			got, err := SolveQuote(strategies.QuoteTask{ExactInput: big.NewInt(100), Candidates: []Candidate{c}, MaxRoutes: 1, InputPolicy: strategies.AbsorbUncoveredInput})
			if err != nil || (got != nil) != tc.wantQuote {
				t.Fatalf("quote = %+v, err %v", got, err)
			}
		})
	}
}
