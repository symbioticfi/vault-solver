package defaultstrategy

import (
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/symbioticfi/vault-solver/internal/solvers/bridgefacilitator/strategies"
	"github.com/symbioticfi/vault-solver/internal/solvers/bridgefacilitator/strategies/types"
)

var solveNow = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// solvingIn is an auction that solves ahead of solveNow by the duration, "" for no solve start.
func solvingIn(t *testing.T, id, requested int64, ahead string) types.AuctionSnapshot {
	t.Helper()
	auction := testAuction(id, requested)
	if ahead != "" {
		d, err := time.ParseDuration(ahead)
		if err != nil {
			t.Fatal(err)
		}
		auction.SolveStart = solveNow.Add(d)
	}
	return auction
}

// decide runs one pass and renders it as "cancel <auction>" and "offer <auction> <principal>".
func decide(t *testing.T, adapter types.AdapterSnapshot, auctions []types.AuctionSnapshot, live ...types.LiveOffer) string {
	t.Helper()
	out, err := New().DecideOffers(t.Context(), types.OfferInput{Now: solveNow, Adapters: []types.AdapterSnapshot{adapter}, Auctions: auctions, LiveOffers: live})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, cancel := range out.Cancels {
		got = append(got, fmt.Sprintf("cancel %d", cancel.AuctionID))
	}
	for _, offer := range out.Offers {
		got = append(got, fmt.Sprintf("offer %d %s", offer.AuctionID, offer.Principal))
	}
	return strings.Join(got, ", ")
}

func open(adapter types.AdapterSnapshot, auction, principal int64) types.LiveOffer {
	return types.LiveOffer{AdapterID: adapter.ID, AuctionID: auction, Principal: big.NewInt(principal), ExpectedReturn: big.NewInt(principal * 2 / 100), Open: true}
}

// The example of SYM-1022: A and B hold all the liquidity when C, which solves first, appears.
func TestStrategyGivesLiquidityToTheAuctionSolvingFirst(t *testing.T) {
	adapter := testAdapter(1, 1_000_000)
	a, b, c := solvingIn(t, 1, 600_000, "6h"), solvingIn(t, 2, 400_000, "4h"), solvingIn(t, 3, 1_000_000, "30m")
	all := []types.AuctionSnapshot{a, b, c}
	for _, step := range []struct {
		name     string
		auctions []types.AuctionSnapshot
		live     []types.LiveOffer
		want     string
	}{
		// One pass: liquidity comes back, the auction solving last giving first, and goes to C.
		{"C appears", all, []types.LiveOffer{open(adapter, 1, 600_000), open(adapter, 2, 400_000)}, "cancel 1, cancel 2, offer 3 1000000"},
		{"C holds it all", all, []types.LiveOffer{open(adapter, 3, 1_000_000)}, ""},
		{"C ended without taking it", []types.AuctionSnapshot{a, b}, nil, "offer 1 600000, offer 2 400000"},
	} {
		if got := decide(t, adapter, step.auctions, step.live...); got != step.want {
			t.Fatalf("%s: %q, want %q", step.name, got, step.want)
		}
	}
}

func TestStrategySolveOrder(t *testing.T) {
	adapter := testAdapter(1, 1_000_000)
	accepted := open(adapter, 1, 1_000_000)
	accepted.Open = false
	for _, tc := range []struct {
		name     string
		auctions []types.AuctionSnapshot
		live     []types.LiveOffer
		want     string
	}{
		// The smaller offer goes out first, then the bid on the earlier auction, in the same pass.
		{"shrinks the offer solving last by what the earlier auction lacks",
			[]types.AuctionSnapshot{solvingIn(t, 1, 600_000, "6h"), solvingIn(t, 2, 400_000, "4h"), solvingIn(t, 3, 300_000, "30m")},
			[]types.LiveOffer{open(adapter, 1, 600_000), open(adapter, 2, 400_000)}, "offer 1 300000, offer 3 300000"},
		{"takes the next offer too when the last one does not cover it",
			[]types.AuctionSnapshot{solvingIn(t, 1, 600_000, "6h"), solvingIn(t, 2, 400_000, "4h"), solvingIn(t, 3, 700_000, "30m")},
			[]types.LiveOffer{open(adapter, 1, 600_000), open(adapter, 2, 400_000)}, "cancel 1, offer 2 300000, offer 3 700000"},
		{"bids on the later auction with what the earlier one leaves",
			[]types.AuctionSnapshot{solvingIn(t, 1, 600_000, "6h"), solvingIn(t, 2, 300_000, "30m")}, nil, "offer 1 600000, offer 2 300000"},
		{"sets the earlier auction's share aside before the later one",
			[]types.AuctionSnapshot{solvingIn(t, 1, 600_000, "6h"), solvingIn(t, 2, 700_000, "30m")}, nil, "offer 1 300000, offer 2 700000"},
		{"any earlier solve start takes an offer that is not about to solve",
			[]types.AuctionSnapshot{solvingIn(t, 1, 1_000_000, "7m"), solvingIn(t, 2, 1_000_000, "6m")},
			[]types.LiveOffer{open(adapter, 1, 1_000_000)}, "cancel 1, offer 2 1000000"},
		{"an offer on an auction solving within the lock keeps its liquidity",
			[]types.AuctionSnapshot{solvingIn(t, 1, 1_000_000, "4m"), solvingIn(t, 2, 1_000_000, "2m")},
			[]types.LiveOffer{open(adapter, 1, 1_000_000)}, ""},
		{"an offer on an auction solving within the lock is not grown",
			[]types.AuctionSnapshot{solvingIn(t, 1, 1_000_000, "3m")},
			[]types.LiveOffer{open(adapter, 1, 300_000)}, ""},
		{"equal solve starts go by auction ID",
			[]types.AuctionSnapshot{solvingIn(t, 1, 1_000_000, "30m"), solvingIn(t, 2, 1_000_000, "30m")},
			[]types.LiveOffer{open(adapter, 1, 1_000_000)}, ""},
		{"an offer on an auction already solving keeps its liquidity",
			[]types.AuctionSnapshot{solvingIn(t, 1, 1_000_000, "-1m"), solvingIn(t, 2, 1_000_000, "30m")},
			[]types.LiveOffer{open(adapter, 1, 1_000_000)}, ""},
		{"an accepted offer keeps its liquidity",
			[]types.AuctionSnapshot{solvingIn(t, 1, 1_000_000, "6h"), solvingIn(t, 2, 1_000_000, "30m")},
			[]types.LiveOffer{accepted}, ""},
		{"nothing is taken for an auction already solving",
			[]types.AuctionSnapshot{solvingIn(t, 1, 1_000_000, "6h"), solvingIn(t, 2, 1_000_000, "-1m")},
			[]types.LiveOffer{open(adapter, 1, 1_000_000)}, ""},
		{"an auction with no solve start ranks last",
			[]types.AuctionSnapshot{solvingIn(t, 1, 1_000_000, ""), solvingIn(t, 2, 1_000_000, "6h")},
			[]types.LiveOffer{open(adapter, 1, 1_000_000)}, "cancel 1, offer 2 1000000"},
		{"nothing is taken for an auction with no solve start",
			[]types.AuctionSnapshot{solvingIn(t, 1, 1_000_000, "6h"), solvingIn(t, 2, 1_000_000, "")},
			[]types.LiveOffer{open(adapter, 1, 1_000_000)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decide(t, adapter, tc.auctions, tc.live...); got != tc.want {
				t.Fatalf("%q, want %q", got, tc.want)
			}
		})
	}
}

// An open offer that no auction sized before it takes from is left as it is.
func TestStrategyOpenOfferGivesOnlyToAnAuctionSizedBeforeIt(t *testing.T) {
	auctions := []types.AuctionSnapshot{solvingIn(t, 1, 600_000, "6h"), solvingIn(t, 2, 400_000, "4h")}
	for _, tc := range []struct {
		name string
		edit func(*types.AdapterSnapshot)
		want string
	}{
		{"a lowered maxAssets", func(a *types.AdapterSnapshot) { a.MaxAssets = big.NewInt(500_000) }, ""},
		{"maxAssets rejecting every request", func(a *types.AdapterSnapshot) { a.MaxAssets = new(big.Int) }, ""},
		// A loan the chain already counts can still be listed live, so a short reading moves nothing.
		{"liquidity reading short", func(a *types.AdapterSnapshot) { a.Fundable = big.NewInt(100_000) }, ""},
		{"liquidity unreadable", func(a *types.AdapterSnapshot) { a.Fundable = nil }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := testAdapter(1, 1_000_000)
			live := []types.LiveOffer{open(adapter, 1, 600_000), open(adapter, 2, 400_000)}
			tc.edit(&adapter)
			if got := decide(t, adapter, auctions, live...); got != tc.want {
				t.Fatalf("%q, want %q", got, tc.want)
			}
		})
	}
}

// Three auctions: the earliest takes from the offer solving last, and the one between them keeps
// what it holds.
func TestStrategyTakesFromTheOfferSolvingLast(t *testing.T) {
	adapter := testAdapter(1, 1_000_000)
	auctions := []types.AuctionSnapshot{solvingIn(t, 1, 400_000, "2h"), solvingIn(t, 2, 600_000, "2h5m"), solvingIn(t, 3, 300_000, "30m")}
	if got := decide(t, adapter, auctions, open(adapter, 1, 400_000), open(adapter, 2, 600_000)); got != "offer 2 300000, offer 3 300000" {
		t.Fatalf("%q, want auction 2 reduced to 300000 and auction 1 untouched", got)
	}
}

// An adapter at maxConcurrent gives the request slot of an open offer, like its liquidity, to an
// auction that solves earlier. There is liquidity for both auctions: only the slot is short.
func TestStrategyGivesTheSlotToTheAuctionSolvingFirst(t *testing.T) {
	for _, tc := range []struct {
		name          string
		requests      int
		solveA, solve string
		want          string
	}{
		{"an earlier auction takes the slot", 49, "6h", "30m", "cancel 1, offer 2 300000"},
		{"a later auction does not", 49, "30m", "6h", ""},
		{"an offer about to solve keeps its slot", 49, "4m", "2m", ""},
		{"a free slot leaves the offer alone", 48, "6h", "30m", "offer 2 300000"},
		// More requests than the limit by themselves cancel nothing: no auction takes the slot.
		{"an adapter already over the limit", 50, "6h", "30m", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			adapter := testAdapter(1, 1_000_000)
			adapter.OpenCount = tc.requests
			auctions := []types.AuctionSnapshot{solvingIn(t, 1, 300_000, tc.solveA), solvingIn(t, 2, 300_000, tc.solve)}
			if got := decide(t, adapter, auctions, open(adapter, 1, 300_000)); got != tc.want {
				t.Fatalf("%q, want %q", got, tc.want)
			}
		})
	}
	// Of two open offers, the one solving last gives its slot up.
	adapter := testAdapter(1, 1_000_000)
	adapter.OpenCount = 48
	auctions := []types.AuctionSnapshot{solvingIn(t, 1, 300_000, "2h"), solvingIn(t, 2, 300_000, "6h"), solvingIn(t, 3, 300_000, "30m")}
	if got := decide(t, adapter, auctions, open(adapter, 1, 300_000), open(adapter, 2, 300_000)); got != "cancel 2, offer 3 300000" {
		t.Fatalf("%q, want the offer solving last cancelled", got)
	}
}

func TestStrategySolveStartLockConfig(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		want         time.Duration
		wantErr      bool
	}{
		{"default", "{}", 5 * time.Minute, false},
		{"configured", "solveStartLock: 2m", 2 * time.Minute, false},
		{"not positive", "solveStartLock: 0s", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var node yaml.Node
			if err := yaml.Unmarshal([]byte(tc.config), &node); err != nil {
				t.Fatal(err)
			}
			strategy, err := NewFromConfig(*node.Content[0], strategies.Deps{})
			if (err != nil) != tc.wantErr || err == nil && strategy.(*Strategy).lock != tc.want {
				t.Fatalf("strategy %+v, err %v", strategy, err)
			}
		})
	}
}

// A shrunk offer is priced like a new one of its size, and cancelled when that size cannot be offered.
func TestStrategyShrunkOfferTerms(t *testing.T) {
	auctions := []types.AuctionSnapshot{solvingIn(t, 1, 600_000, "6h"), solvingIn(t, 2, 300_000, "30m")}
	// An auction maximum of 2 bps leaves the adapter's floor, not the auction minimum, setting the price.
	auctions[0].MaxRateBps, auctions[1].MaxRateBps = 2, 2
	adapter := testAdapter(1, 600_000)
	adapter.MinYieldPpm = big.NewInt(190)
	out, err := New().DecideOffers(t.Context(), types.OfferInput{Now: solveNow, Adapters: []types.AdapterSnapshot{adapter}, Auctions: auctions, LiveOffers: []types.LiveOffer{open(adapter, 1, 600_000)}})
	if err != nil {
		t.Fatal(err)
	}
	// 300000 at the 190 ppm floor is 57, plus the partial-consumption margin of 2. The smaller
	// offer comes before the bid it makes room for.
	if len(out.Cancels) != 0 || len(out.Offers) != 2 || out.Offers[0].AuctionID != 1 || out.Offers[0].Principal.Int64() != 300_000 || out.Offers[0].ExpectedReturn.Int64() != 59 {
		t.Fatalf("cancels %+v offers %+v, want auction 1 re-posted at 300000 for 59 first", out.Cancels, out.Offers)
	}
	if err := types.ValidateYield(out.Offers[0].ExpectedReturn, out.Offers[0].Principal, adapter.MinYieldPpm, auctions[0].MaxRateBps, auctions[0].RateBasisSeconds); err != nil {
		t.Fatalf("the smaller offer breaks the adapter floor or the auction bounds: %v", err)
	}

	// The earlier auction now lacks 400000, which would leave 200000: under the adapter's minimum.
	auctions[1].AmountRequested = big.NewInt(400_000)
	adapter.MinAssets = big.NewInt(250_000)
	if got := decide(t, adapter, auctions, open(adapter, 1, 600_000)); got != "cancel 1, offer 2 400000" {
		t.Fatalf("%q, want the offer cancelled: 200000 is below minAssets", got)
	}
}

// adapterAccepts is ThreeFAdapter.onRequestConsumed's checks on what a consume delivers: the
// per-request size limits and yieldAssets.mulDiv(YIELD_PRECISION, principalAssets) >= minYieldPerRequest.
func adapterAccepts(adapter types.AdapterSnapshot, principal, yield *big.Int) bool {
	rate := new(big.Int).Mul(yield, big.NewInt(1_000_000))
	return yield.Sign() > 0 && principal.Cmp(adapter.MinAssets) >= 0 && principal.Cmp(adapter.MaxAssets) <= 0 &&
		rate.Div(rate, principal).Cmp(adapter.MinYieldPpm) >= 0
}

// Every offer the strategy re-posts smaller must pass the adapter's on-chain checks, consumed whole
// or in part: 3F pro-rates a partial consume's return downwards.
func TestStrategyShrunkOffersPassTheAdapterChecks(t *testing.T) {
	shrunk := 0
	for _, floorPpm := range []int64{0, 1, 190, 80_000} {
		for _, lacking := range []int64{1, 7, 333_333, 500_000, 599_990, 600_000} {
			for _, maxAssets := range []int64{1_000_000, 250_000} {
				adapter := testAdapter(1, 600_000)
				adapter.MinYieldPpm, adapter.MinAssets, adapter.MaxAssets = big.NewInt(floorPpm), big.NewInt(10), big.NewInt(maxAssets)
				// A 10% auction maximum leaves room above every floor here.
				later, sooner := solvingIn(t, 1, 600_000, "6h"), solvingIn(t, 2, lacking, "30m")
				later.MaxRateBps, sooner.MaxRateBps = 1000, 1000
				out, err := New().DecideOffers(t.Context(), types.OfferInput{Now: solveNow, Adapters: []types.AdapterSnapshot{adapter},
					Auctions: []types.AuctionSnapshot{later, sooner}, LiveOffers: []types.LiveOffer{open(adapter, 1, 600_000)}})
				if err != nil {
					t.Fatal(err)
				}
				for _, offer := range out.Offers {
					if offer.AuctionID != 1 || offer.Principal.Int64() >= 600_000 {
						continue
					}
					shrunk++
					if !adapterAccepts(adapter, offer.Principal, offer.ExpectedReturn) {
						t.Fatalf("floor %d, lacking %d, maxAssets %d: adapter rejects %s for %s", floorPpm, lacking, maxAssets, offer.Principal, offer.ExpectedReturn)
					}
					// Partial consumes down to the size the partial-consumption margin covers.
					margin := max(2, (offer.Principal.Int64()+999_999)/1_000_000)
					for _, part := range []int64{offer.Principal.Int64() - 1, offer.Principal.Int64() / 2, offer.Principal.Int64()/margin + 1} {
						if part < adapter.MinAssets.Int64() {
							continue
						}
						partial := big.NewInt(part)
						yield := new(big.Int).Mul(offer.ExpectedReturn, partial)
						if !adapterAccepts(adapter, partial, yield.Div(yield, offer.Principal)) {
							t.Fatalf("floor %d: adapter rejects a partial consume of %d of %s for %s", floorPpm, part, offer.Principal, offer.ExpectedReturn)
						}
					}
				}
			}
		}
	}
	if shrunk < 20 {
		t.Fatalf("only %d offers were re-posted smaller: the cases no longer exercise shrinking", shrunk)
	}
}
