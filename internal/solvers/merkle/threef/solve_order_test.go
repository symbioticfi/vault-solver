package threef

import (
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/threef"
)

// solveOrderFixture is one market with 1,000,000 of cash and budget and one auction per entry of
// solveIn: its requested amount and how far ahead of the bot's clock it solves ("" for no solve start).
func solveOrderFixture(t *testing.T, auctions ...struct {
	requested string
	solveIn   string
}) (*offerBot, *fakeClient, offerMarket) {
	t.Helper()
	bot, client, market := testBot(t)
	bot.SolveLock = 5 * time.Minute
	market.Budget, market.AvailableCash, market.MaxPrincipal = big.NewInt(1_000_000), big.NewInt(1_000_000), big.NewInt(1_000_000)
	market.MinimumYield1e8 = big.NewInt(0)
	client.auctions = nil
	for i, spec := range auctions {
		request := common.BigToAddress(big.NewInt(int64(0x1000 + i)))
		market.EligibleRequests[request] = true
		auction := testAuction(market, float32(i+1), request)
		auction.AmountRequested = *threef.NewNullableString(&spec.requested)
		if spec.solveIn != "" {
			ahead, err := time.ParseDuration(spec.solveIn)
			if err != nil {
				t.Fatal(err)
			}
			start := bot.Now().Add(ahead).UTC().Format(time.RFC3339)
			auction.SolveStartTime = *threef.NewNullableString(&start)
		}
		client.auctions = append(client.auctions, auction)
	}
	return bot, client, market
}

// hold lists an unaccepted offer of amount on the fixture's auction.
func (f *fakeClient) hold(m offerMarket, auction int, amount string) {
	row := testOffer(m, float32(auction), "SUBMITTED", amount)
	row.Id, row.Nonce, row.RequestId = float32(100+auction), strconv.Itoa(100+auction), f.auctions[auction-1].RequestId
	f.offers = append(f.offers, row)
}

// pass runs one tick, then makes the listing show what the bot cancelled and posted, as 3F does
// by the next pass. It fails if the open offers ever promise more than the market's cash.
func (f *fakeClient) pass(t *testing.T, bot *offerBot, m offerMarket) {
	t.Helper()
	cancelled, created := len(f.cancelled), len(f.created)
	if err := bot.Tick(t.Context(), m, f.auctions); err != nil {
		t.Fatal(err)
	}
	for _, id := range f.cancelled[cancelled:] {
		for i := range f.offers {
			if f.offers[i].Id == float32(id) {
				f.offers[i].Status = "CANCELLED"
			}
		}
	}
posts:
	for _, posted := range f.created[created:] {
		for i := range f.offers {
			// A POST under a listed offer's auction and nonce updates that offer.
			if f.offers[i].AuctionId == posted.AuctionId && f.offers[i].Nonce == posted.Nonce {
				f.offers[i].Amount, f.offers[i].ExpectedReturn, f.offers[i].Expiration = posted.Amount, posted.ExpectedReturn, posted.Expiration
				continue posts
			}
		}
		row := testOffer(m, posted.AuctionId, "SUBMITTED", posted.Amount)
		row.Id, row.RequestId = f.createdIDs[fmt.Sprintf("%v/%s", posted.AuctionId, posted.Nonce)], f.auctions[int(posted.AuctionId)-1].RequestId
		row.ExpectedReturn, row.Nonce, row.Expiration = posted.ExpectedReturn, posted.Nonce, posted.Expiration
		f.offers = append(f.offers, row)
	}
	if total := f.open(); total > m.AvailableCash.Int64() {
		t.Fatalf("open offers promise %d of %s cash", total, m.AvailableCash)
	}
}

// open is the principal of every unaccepted offer listed.
func (f *fakeClient) open() (total int64) {
	for _, offer := range f.offers {
		if offer.Status == "SUBMITTED" {
			amount, _ := new(big.Int).SetString(offer.Amount, 10)
			total += amount.Int64()
		}
	}
	return total
}

// held is the principal offered on each auction, in auction order.
func (f *fakeClient) held() string {
	amounts := make([]string, len(f.auctions))
	for i := range amounts {
		amounts[i] = "0"
	}
	for _, offer := range f.offers {
		if offer.Status == "SUBMITTED" || offer.Status == "ACCEPTED" {
			amounts[int(offer.AuctionId)-1] = offer.Amount
		}
	}
	return strings.Join(amounts, " ")
}

type auctionSpec = struct {
	requested string
	solveIn   string
}

// The example of SYM-1022: A and B hold all the cash when C, which solves first, appears.
func TestTickGivesCashToTheAuctionSolvingFirst(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"600000", "6h"}, auctionSpec{"400000", "4h"}, auctionSpec{"1000000", "30m"})
	client.hold(market, 1, "600000")
	client.hold(market, 2, "400000")

	// One pass takes the cash back from both and bids it on C; the next finds nothing to change.
	for _, want := range []string{"0 0 1000000", "0 0 1000000"} {
		client.pass(t, bot, market)
		if got := client.held(); got != want {
			t.Fatalf("open offers = %s, want %s", got, want)
		}
	}

	// C ends without taking the cash: A and B are bid on again.
	client.offers[len(client.offers)-1].Status, client.auctions[2].Status = "NOT_ACCEPTED", "CLOSED"
	for _, want := range []string{"600000 400000 0", "600000 400000 0"} {
		client.pass(t, bot, market)
		if got := client.held(); got != want {
			t.Fatalf("open offers after C resolved = %s, want %s", got, want)
		}
	}
}

// An auction whose solve start cannot be read is ignored: it is not bid on, and the offer on it
// neither gives cash up nor gets more.
func TestTickIgnoresAnAuctionWithAnUnreadableSolveStart(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"1000000", ""}, auctionSpec{"400000", "4h"}, auctionSpec{"1000000", "30m"}, auctionSpec{"1000000", ""})
	client.auctions[0].SolveStartTime, client.auctions[3].SolveStartTime = *threef.NewNullableString(new("soon")), *threef.NewNullableString(new("soon"))
	client.hold(market, 1, "600000")
	client.hold(market, 2, "400000")

	for _, want := range []string{"600000 0 400000 0", "600000 0 400000 0"} {
		client.pass(t, bot, market)
		if got := client.held(); got != want {
			t.Fatalf("open offers = %s, want %s", got, want)
		}
	}
}

// An offer gives up only what the earlier auction lacks: it is re-posted smaller under its nonce,
// at the return a new bid of that size carries, and the earlier auction is bid on in the same pass.
func TestTickShrinksTheOfferSolvingLastForAnEarlierAuction(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"600000", "6h"}, auctionSpec{"400000", "4h"}, auctionSpec{"300000", "30m"})
	market.MinimumYield1e8 = big.NewInt(19000)
	client.hold(market, 1, "600000")
	client.hold(market, 2, "400000")
	// The policy floor of 190 ppm plus the partial-fill margin, as a new bid is priced.
	client.offers[0].ExpectedReturn, client.offers[1].ExpectedReturn = "116", "78"

	client.pass(t, bot, market)
	if len(client.cancelled) != 0 || len(client.created) != 2 || client.created[1].AuctionId != 3 || client.created[1].Amount != "300000" {
		t.Fatalf("cancelled %v, created %+v; want one re-post, then a bid of 300000 on auction 3", client.cancelled, client.created)
	}
	shrunk := client.created[0]
	if shrunk.AuctionId != 1 || shrunk.Nonce != "101" || shrunk.Amount != "300000" || shrunk.ExpectedReturn != "59" {
		t.Fatalf("re-post = %+v, want auction 1 at 300000 for a return of 59 under nonce 101", shrunk)
	}
	principal, yield := big.NewInt(300000), big.NewInt(59)
	if problem, err := termsMismatch(market, principal, yield, client.auctions[0]); err != nil || problem != "" {
		t.Fatalf("the smaller offer breaks the policy or the auction bounds: %q %v", problem, err)
	}
	for _, want := range []string{"300000 400000 300000", "300000 400000 300000"} {
		client.pass(t, bot, market)
		if got := client.held(); got != want {
			t.Fatalf("open offers = %s, want %s", got, want)
		}
	}
}

// A smaller re-post that 3F refuses leaves the cash where it is, so the offer is then withdrawn.
func TestTickWithdrawsTheOfferWhenShrinkingIsRefused(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"600000", "6h"}, auctionSpec{"300000", "30m"})
	market.AvailableCash = big.NewInt(600_000)
	client.hold(market, 1, "600000")
	client.offers[0].ExpectedReturn = "120"
	client.createErr = &apiStatusError{status: 409, operation: "create offer"}
	if err := bot.Tick(t.Context(), market, client.auctions); err == nil {
		t.Fatal("missing refusal")
	}
	client.createErr = nil
	client.pass(t, bot, market)
	if len(client.cancelled) != 1 {
		t.Fatalf("cancelled %v, want the offer withdrawn", client.cancelled)
	}
}

func TestTickSolveOrderLeavesOffersAlone(t *testing.T) {
	for _, tc := range []struct {
		name     string
		auctions []auctionSpec
		accepted bool
	}{
		{"the holder solves within the lock", []auctionSpec{{"1000000", "4m"}, {"1000000", "2m"}}, false},
		{"equal solve starts", []auctionSpec{{"1000000", "30m"}, {"1000000", "30m"}}, false},
		{"the holder is already solving", []auctionSpec{{"1000000", "-1m"}, {"1000000", "30m"}}, false},
		{"the holder's offer is accepted", []auctionSpec{{"1000000", "6h"}, {"1000000", "30m"}}, true},
		{"the other auction has no solve start", []auctionSpec{{"1000000", "6h"}, {"1000000", ""}}, false},
		{"the other auction is already solving", []auctionSpec{{"1000000", "6h"}, {"1000000", "-1m"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bot, client, market := solveOrderFixture(t, tc.auctions...)
			client.hold(market, 1, "1000000")
			if tc.accepted {
				client.offers[0].Status = "ACCEPTED"
			}
			client.pass(t, bot, market)
			client.pass(t, bot, market)
			if got := client.held(); len(client.cancelled) != 0 || got != "1000000 0" {
				t.Fatalf("cancelled %v, open offers %s; want the offer to keep its cash", client.cancelled, got)
			}
		})
	}
}

// Any earlier solve start takes the cash of an offer that is not about to solve.
func TestTickSolveOrderNeedsNoGap(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"1000000", "7m"}, auctionSpec{"1000000", "6m"})
	client.hold(market, 1, "1000000")
	for range 2 {
		client.pass(t, bot, market)
		if got := client.held(); got != "0 1000000" {
			t.Fatalf("open offers = %s, want the cash on the auction solving first", got)
		}
	}
}

// An offer about to solve is not grown, and a drop in cash is taken from the offers solving after it,
// the last one first.
func TestTickLeavesTheOfferAboutToSolve(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"1000000", "3m"}, auctionSpec{"400000", "30m"}, auctionSpec{"400000", "6h"})
	client.hold(market, 1, "300000")
	client.hold(market, 2, "400000")
	client.hold(market, 3, "200000")
	client.pass(t, bot, market)
	if got := client.held(); got != "300000 400000 300000" {
		t.Fatalf("open offers = %s, want the free cash on the offer that is not about to solve", got)
	}
	market.AvailableCash = big.NewInt(500_000)
	client.pass(t, bot, market)
	if got := client.held(); got != "300000 200000 0" {
		t.Fatalf("open offers = %s, want the cut on the offers solving last", got)
	}
}

func TestTickSolveOrderRanksMissingSolveStartLast(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"1000000", ""}, auctionSpec{"1000000", "6h"})
	client.hold(market, 1, "1000000")
	for _, want := range []string{"0 1000000", "0 1000000"} {
		client.pass(t, bot, market)
		if got := client.held(); got != want {
			t.Fatalf("open offers = %s, want %s", got, want)
		}
	}
}

// An offer is never grown with cash an earlier auction still wants.
func TestTickSolveOrderGrowsTheEarlierOfferFirst(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"600000", "6h"}, auctionSpec{"600000", "4h"})
	client.hold(market, 1, "300000")
	client.hold(market, 2, "300000")
	client.pass(t, bot, market)
	// 400,000 is free: B takes its 300,000 and A the 100,000 left, in either order.
	client.pass(t, bot, market)
	if len(client.created) != 2 || len(client.cancelled) != 0 {
		t.Fatalf("created %+v cancelled %v, want two re-posts", client.created, client.cancelled)
	}
	grown := map[float32]string{}
	for _, posted := range client.created {
		grown[posted.AuctionId] = posted.Amount
	}
	if grown[1] != "400000" || grown[2] != "600000" {
		t.Fatalf("re-posted principals = %v, want A at 400000 and B at 600000", grown)
	}
}

// crossChainSide is one chain of a cross-chain plan: the fixture's bot, 3F listing and market.
type crossChainSide struct {
	bot    *offerBot
	client *fakeClient
	market offerMarket
}

// crossChainFixture is an Ethereum market and one on another chain funded by bridging the same
// token: one auction each, in the order given.
func crossChainFixture(t *testing.T, ethereum, remote auctionSpec) (eth, base *crossChainSide) {
	t.Helper()
	eth, base = &crossChainSide{}, &crossChainSide{}
	eth.bot, eth.client, eth.market = solveOrderFixture(t, ethereum)
	base.bot, base.client, base.market = solveOrderFixture(t, remote)
	base.market.ChainID, base.market.Policy, base.market.Asset = 8453, common.HexToAddress("0x51"), common.HexToAddress("0x8335")
	deposit := threef.AuctionDepositAssetDto{Address: strings.ToLower(base.market.Asset.Hex())}
	base.client.auctions[0].DepositAsset = *threef.NewNullableAuctionDepositAssetDto(&deposit)
	return eth, base
}

// plan sizes both chains in one plan on the shared ledger: fundable is what Ethereum can fund of
// the token, manager what is already on the other chain. bridged false gives each chain its own cash.
func (eth *crossChainSide) plan(t *testing.T, base *crossChainSide, fundable, manager int64, bridged bool) {
	t.Helper()
	token := eth.market.Asset
	if !bridged {
		token = common.HexToAddress("0xdac1")
	}
	reserved := map[common.Address]*big.Int{token: new(big.Int)}
	chain := chainCash{token: token, asset: base.market.Asset, cash: remoteCash{Manager: big.NewInt(manager), Transit: new(big.Int), Committed: new(big.Int)}, fundable: big.NewInt(fundable)}
	ethereum, remote := sharedCash(reserved, []chainCash{chain})
	eth.market.LiveCash = func() *big.Int {
		cash, _ := ethereum(mintMarket{Asset: eth.market.Asset}, big.NewInt(fundable))
		return cash
	}
	base.market.LiveCash = func() *big.Int {
		cash, _ := remote[0](mintMarket{Asset: base.market.Asset}, big.NewInt(manager))
		return cash
	}
	books := []*offerBook{
		{bot: eth.bot, account: eth.market.Account, chainID: eth.market.ChainID, markets: []offerMarket{eth.market}, auctions: eth.client.auctions, offers: eth.client.offers,
			held: func(asset common.Address) *big.Int { return reserved[asset] }},
		{bot: base.bot, account: base.market.Account, chainID: base.market.ChainID, markets: []offerMarket{base.market}, auctions: base.client.auctions, offers: base.client.offers,
			held: func(common.Address) *big.Int { return chain.cash.Committed }},
	}
	if _, err := runOffers(t.Context(), books, true); err != nil {
		t.Fatal(err)
	}
}

// Chains that share one token's cash are sized in one plan: it goes to the auction that solves
// first on whichever chain it is.
func TestTickSolveOrderAcrossMarketsOfOnePool(t *testing.T) {
	// resized reports a re-post that changes what the fixture's 1,000,000 offer holds.
	resized := func(posted threef.CreateOfferDto) bool { return posted.Amount != "1000000" }
	t.Run("an earlier auction elsewhere takes the cash back", func(t *testing.T) {
		eth, base := crossChainFixture(t, auctionSpec{"1000000", "6h"}, auctionSpec{"400000", "30m"})
		eth.client.hold(eth.market, 1, "1000000")
		eth.plan(t, base, 1_000_000, 0, true)
		// The later offer keeps what the earlier auction leaves.
		if len(eth.client.cancelled) != 0 || len(eth.client.created) != 1 || eth.client.created[0].Amount != "600000" {
			t.Fatalf("cancelled %v, created %+v; want the offer re-posted at 600000", eth.client.cancelled, eth.client.created)
		}
		if len(base.client.created) != 1 || base.client.created[0].Amount != "400000" {
			t.Fatalf("the earlier auction got %+v, want a bid of 400000", base.client.created)
		}
	})
	t.Run("another pool's auctions do not", func(t *testing.T) {
		eth, base := crossChainFixture(t, auctionSpec{"1000000", "6h"}, auctionSpec{"400000", "30m"})
		eth.client.hold(eth.market, 1, "1000000")
		eth.plan(t, base, 1_000_000, 0, false)
		if len(eth.client.cancelled) != 0 || slices.ContainsFunc(eth.client.created, resized) {
			t.Fatalf("cancelled %v created %+v, want the offer to keep its cash", eth.client.cancelled, eth.client.created)
		}
	})
	t.Run("cash already on this chain is not given up", func(t *testing.T) {
		eth, base := crossChainFixture(t, auctionSpec{"400000", "30m"}, auctionSpec{"1000000", "6h"})
		base.client.hold(base.market, 1, "1000000")
		// Ethereum has nothing to fund with: the 1,000,000 is all on the other chain.
		eth.plan(t, base, 0, 1_000_000, true)
		if len(base.client.cancelled) != 0 || slices.ContainsFunc(base.client.created, resized) || len(eth.client.created) != 0 {
			t.Fatalf("cancelled %v created %+v, bid on Ethereum %+v; want nothing: releasing the offer frees nothing there", base.client.cancelled, base.client.created, eth.client.created)
		}
	})
	t.Run("a chain uses its own cash before the shared", func(t *testing.T) {
		// 800,000 is shared and all of it is held on an auction solving in 6h. The other chain has
		// 200,000 of its own and an auction solving in 30m that wants 900,000.
		eth, base := crossChainFixture(t, auctionSpec{"800000", "6h"}, auctionSpec{"900000", "30m"})
		eth.client.hold(eth.market, 1, "800000")
		eth.plan(t, base, 800_000, 200_000, true)
		// The earlier auction takes 700,000 of the shared cash: the later offer keeps 100,000.
		if len(eth.client.created) != 1 || eth.client.created[0].Amount != "100000" || len(base.client.created) != 1 || base.client.created[0].Amount != "900000" {
			t.Fatalf("re-posted %+v, bid elsewhere %+v; want 100000 and 900000", eth.client.created, base.client.created)
		}
	})
}

// Two pairs of one account share its cash: the plan moves it between their auctions in one pass.
func TestPlanMovesCashBetweenMarketsOfOneBook(t *testing.T) {
	bot, client, later := solveOrderFixture(t, auctionSpec{"1000000", "6h"}, auctionSpec{"400000", "30m"})
	client.hold(later, 1, "1000000")
	sooner := later
	sooner.Policy, sooner.UnderlyingAsset = common.HexToAddress("0x51"), common.HexToAddress("0x61")
	second := common.HexToAddress(client.auctions[1].RequestId)
	sooner.EligibleRequests = map[common.Address]bool{second: true}
	delete(later.EligibleRequests, second)
	book := &offerBook{bot: bot, account: later.Account, chainID: later.ChainID, markets: []offerMarket{later, sooner}, auctions: client.auctions, offers: client.offers}
	client.beforeCreate = func(posted threef.CreateOfferDto) {
		if posted.AuctionId == 2 && len(client.created) != 1 {
			t.Fatalf("bid on the earlier auction before the later offer gave its cash up: %+v", client.created)
		}
	}
	changed, err := runOffers(t.Context(), []*offerBook{book}, true)
	if err != nil || !changed || len(client.cancelled) != 0 || len(client.created) != 2 {
		t.Fatalf("changed %t err %v cancelled %v created %+v", changed, err, client.cancelled, client.created)
	}
	if shrunk, bid := client.created[0], client.created[1]; shrunk.AuctionId != 1 || shrunk.Amount != "600000" || bid.AuctionId != 2 || bid.Amount != "400000" {
		t.Fatalf("created %+v; want auction 1 re-posted at 600000, then 400000 bid on auction 2", client.created)
	}
}

// Nothing is promised on cash that did not come back.
func TestPlanStopsWhenAWithdrawalFails(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"1000000", "6h"}, auctionSpec{"1000000", "30m"})
	client.hold(market, 1, "1000000")
	client.cancelErr = errors.New("cancel request failed")
	if err := bot.Tick(t.Context(), market, client.auctions); !errors.Is(err, client.cancelErr) {
		t.Fatalf("err = %v, want the failed cancel", err)
	}
	if len(client.created) != 0 {
		t.Fatalf("created %+v, want no bid on cash still held", client.created)
	}
}

// Before unanswered auctions are checked, a pass only withdraws what its markets cannot support:
// it neither grows an offer nor takes cash for an auction it has not checked yet.
func TestPlanWithoutCreateOnlyWithdraws(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"1000000", "6h"}, auctionSpec{"800000", "4h"}, auctionSpec{"1000000", "30m"})
	client.hold(market, 1, "500000")
	client.hold(market, 2, "400000")
	run := func(cash int64) (bool, error) {
		market.AvailableCash = big.NewInt(cash)
		book := &offerBook{bot: bot, account: market.Account, chainID: market.ChainID, markets: []offerMarket{market}, auctions: client.auctions, offers: client.offers}
		return runOffers(t.Context(), []*offerBook{book}, false)
	}
	if changed, err := run(1_000_000); err != nil || changed || len(client.created)+len(client.cancelled) != 0 {
		t.Fatalf("changed %t err %v created %+v cancelled %v; want nothing sent", changed, err, client.created, client.cancelled)
	}
	// 200,000 short: the offer solving last gives it up.
	if changed, err := run(700_000); err != nil || !changed || len(client.cancelled) != 0 || len(client.created) != 1 || client.created[0].AuctionId != 1 || client.created[0].Amount != "300000" {
		t.Fatalf("changed %t err %v created %+v cancelled %v; want auction 1 re-posted at 300000", changed, err, client.created, client.cancelled)
	}
}

// A bid 3F refuses stops the rest of its own book only.
func TestPlanFailureInOneBookLeavesTheOthers(t *testing.T) {
	bot, client, market := solveOrderFixture(t, auctionSpec{"300000", "6h"})
	otherBot, otherClient, other := solveOrderFixture(t, auctionSpec{"300000", "6h"})
	other.ChainID = 8453
	client.createErr = &apiStatusError{status: 400, operation: "create offer"}
	books := []*offerBook{
		{bot: bot, account: market.Account, chainID: market.ChainID, markets: []offerMarket{market}, auctions: client.auctions},
		{bot: otherBot, account: other.Account, chainID: other.ChainID, markets: []offerMarket{other}, auctions: otherClient.auctions},
	}
	changed, err := runOffers(t.Context(), books, true)
	if err == nil || !strings.Contains(err.Error(), "3F offer rejected") || !changed || len(otherClient.created) != 1 {
		t.Fatalf("changed %t err %v other book created %+v; want the refusal reported and the other bid sent", changed, err, otherClient.created)
	}
}

// policyAccepts is what ThreeFPolicy.consume checks on the amounts a mint brings: assets above zero,
// yieldAssets * YIELD_PRECISION / assets at or above the minimum, and the pair budget not exceeded.
func policyAccepts(m offerMarket, assets, yield *big.Int) bool {
	if assets.Sign() <= 0 || assets.Cmp(m.Budget) > 0 {
		return false
	}
	rate := new(big.Int).Mul(yield, big.NewInt(100_000_000))
	return rate.Div(rate, assets).Cmp(m.MinimumYield1e8) >= 0
}

// Every offer review re-posts smaller must pass the policy's on-chain checks, minted whole or in
// part (3F pro-rates a partial fill's return downwards), and stay inside the request's mint cap.
func TestReviewShrunkOffersPassThePolicyChecks(t *testing.T) {
	request := common.HexToAddress("0x1000000000000000000000000000000000000001")
	held := big.NewInt(600_000)
	shrunk := 0
	for _, floor1e8 := range []int64{0, 1, 19_000, 2_000_000} {
		for _, short := range []int64{1, 7, 333_333, 500_000, 599_990, 599_999} {
			for _, maxPrincipal := range []int64{1_000_000, 250_000} {
				m := testMarket()
				m.MinimumYield1e8, m.MaxPrincipal = big.NewInt(floor1e8), big.NewInt(maxPrincipal)
				auction := testAuction(m, 1, request)
				auction.AdditionalProperties[exactMaxRateKey] = "1000" // 10%: room above every floor here
				price, err := offerReturn(m, held, auction)
				if err != nil {
					t.Fatal(err)
				}
				offer := liveOffer{dto: threef.OfferDto{RequestId: request.Hex(), AuctionId: 1, Nonce: "10"}, id: 12, auctionID: 1, asset: m.Asset, amount: held, expectedReturn: price}
				bot := &offerBot{Client: &fakeClient{}, ExpiryBuffer: time.Hour, SolveLock: 5 * time.Minute}
				reason, update, err := bot.review(m, offer, nil, auction, held, held, big.NewInt(-short), "")
				if err != nil {
					t.Fatal(err)
				}
				if update == nil {
					if reason == "" {
						t.Fatalf("floor %d, short %d: the offer kept principal it no longer has", floor1e8, short)
					}
					continue
				}
				shrunk++
				principal, _ := new(big.Int).SetString(update.Amount, 10)
				yield, _ := new(big.Int).SetString(update.ExpectedReturn, 10)
				if principal.Int64() > held.Int64()-short || principal.Cmp(m.MaxPrincipal) > 0 || update.Nonce != "10" {
					t.Fatalf("floor %d, short %d: re-post %+v holds more than fits or left its nonce", floor1e8, short, update)
				}
				if !policyAccepts(m, principal, yield) {
					t.Fatalf("floor %d, short %d: policy rejects %s for %s", floor1e8, short, principal, yield)
				}
				// Partial fills down to the size the partial-fill margin covers.
				margin := max(2, (principal.Int64()+999_999)/1_000_000)
				for _, part := range []int64{principal.Int64() - 1, principal.Int64() / 2, principal.Int64()/margin + 1} {
					if part <= 0 {
						continue
					}
					partial := big.NewInt(part)
					prorated := new(big.Int).Mul(yield, partial)
					if !policyAccepts(m, partial, prorated.Div(prorated, principal)) {
						t.Fatalf("floor %d: policy rejects a partial fill of %d of %s for %s", floor1e8, part, principal, yield)
					}
				}
			}
		}
	}
	if shrunk < 20 {
		t.Fatalf("only %d offers were re-posted smaller: the cases no longer exercise shrinking", shrunk)
	}
}
