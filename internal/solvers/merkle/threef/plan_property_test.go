package threef

import (
	"fmt"
	"math/big"
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/symbioticfi/vault-solver/api/threef"
)

// planChain is one chain of a random plan scenario: its 3F listing and the markets funded there.
type planChain struct {
	bot     *offerBot
	client  *fakeClient
	markets []offerMarket
	// market is the index of the market each auction belongs to.
	market []int
}

// planScenario is one or two chains drawing on fundable of Ethereum cash; the second also has
// local of its own.
type planScenario struct {
	chains          []*planChain
	fundable, local int64
	text            strings.Builder
}

var planNow = time.Unix(1900000000, 0)

func randomPlanScenario(r *rand.Rand) *planScenario {
	sc := &planScenario{fundable: int64(r.Intn(16)) * 100_000}
	chains := 1 + r.Intn(2)
	if chains == 2 {
		sc.local = int64(r.Intn(6)) * 100_000
	}
	fmt.Fprintf(&sc.text, "fundable %d local %d\n", sc.fundable, sc.local)
	starts := []string{"", "", "-5m", "3m", "7m", "30m", "30m", "45m", "2h", "6h"}
	for c := range chains {
		chain := &planChain{client: &fakeClient{}}
		chain.bot = &offerBot{Client: chain.client, Send: true, ExpiryBuffer: 5 * time.Minute, SolveLock: 5 * time.Minute, Now: func() time.Time { return planNow }}
		for i := range 1 + r.Intn(2) {
			m := testMarket()
			m.ChainID = uint64(1 + c*8452)
			if c == 1 {
				m.Asset = common.HexToAddress("0x8335")
			}
			m.Policy, m.UnderlyingAsset = common.BigToAddress(big.NewInt(int64(0x50+i))), common.BigToAddress(big.NewInt(int64(0x600+i)))
			m.EligibleRequests, m.MinimumYield1e8 = map[common.Address]bool{}, new(big.Int)
			m.Budget, m.MaxPrincipal = big.NewInt(int64(1+r.Intn(15))*100_000), big.NewInt(1_000_000_000)
			if r.Intn(4) == 0 {
				m.MaxPrincipal, m.CapPerRequest = big.NewInt(int64(2+r.Intn(5))*100_000), true
			}
			fmt.Fprintf(&sc.text, "chain %d market %d budget %s max %s\n", c, i, m.Budget, m.MaxPrincipal)
			chain.markets = append(chain.markets, m)
		}
		for i := range 1 + r.Intn(5) {
			mi := r.Intn(len(chain.markets))
			m := chain.markets[mi]
			request := common.BigToAddress(big.NewInt(int64(0x1000 + 100*c + i)))
			m.EligibleRequests[request] = true
			auction := testAuction(m, float32(i+1), request)
			requested := (1 + r.Intn(10)) * 100_000
			text := strconv.Itoa(requested)
			auction.AmountRequested = *threef.NewNullableString(&text)
			solveIn := starts[r.Intn(len(starts))]
			if solveIn != "" {
				ahead, _ := time.ParseDuration(solveIn)
				start := planNow.Add(ahead).UTC().Format(time.RFC3339)
				auction.SolveStartTime = *threef.NewNullableString(&start)
			}
			chain.client.auctions = append(chain.client.auctions, auction)
			chain.market = append(chain.market, mi)
			held := "-"
			if r.Intn(2) == 0 {
				status := "SUBMITTED"
				if r.Intn(5) == 0 {
					status = "ACCEPTED"
				}
				amount := big.NewInt(int64(1+r.Intn(requested/100_000)) * 100_000)
				row := testOffer(m, float32(i+1), status, amount.String())
				price, _ := offerReturn(m, amount, auction)
				row.Id, row.Nonce, row.RequestId, row.ExpectedReturn = float32(100+i+1), strconv.Itoa(100+i+1), request.Hex(), price.String()
				chain.client.offers = append(chain.client.offers, row)
				held = status + " " + amount.String()
			}
			fmt.Fprintf(&sc.text, "chain %d auction %d market %d requested %d solveIn %q held %s\n", c, i+1, mi, requested, solveIn, held)
		}
		sc.chains = append(sc.chains, chain)
	}
	return sc
}

// listed applies what a chain's bot cancelled and posted since the marks to a copy of its listing.
func (c *planChain) listed(cancelled, created int) []threef.OfferDto {
	offers := append([]threef.OfferDto(nil), c.client.offers...)
	for _, id := range c.client.cancelled[cancelled:] {
		for i := range offers {
			if offers[i].Id == float32(id) {
				offers[i].Status = "CANCELLED"
			}
		}
	}
posts:
	for _, posted := range c.client.created[created:] {
		for i := range offers {
			if offers[i].AuctionId == posted.AuctionId && offers[i].Nonce == posted.Nonce {
				offers[i].Amount, offers[i].ExpectedReturn, offers[i].Expiration = posted.Amount, posted.ExpectedReturn, posted.Expiration
				continue posts
			}
		}
		row := testOffer(c.markets[0], posted.AuctionId, "SUBMITTED", posted.Amount)
		row.Id, row.RequestId = c.client.createdIDs[fmt.Sprintf("%v/%s", posted.AuctionId, posted.Nonce)], c.client.auctions[int(posted.AuctionId)-1].RequestId
		row.ExpectedReturn, row.Nonce, row.Expiration = posted.ExpectedReturn, posted.Nonce, posted.Expiration
		offers = append(offers, row)
	}
	return offers
}

// planState is what every chain's offers hold, read from their listings.
type planState struct {
	// held is each chain's live principal; open reports whether any of it is unaccepted.
	held []int64
	open []bool
	// amount and accepted are per chain and auction; pair per chain and market.
	amount   [][]int64
	accepted [][]bool
	pair     [][]int64
}

func (sc *planScenario) state(listings [][]threef.OfferDto) planState {
	var st planState
	for c, chain := range sc.chains {
		amount, accepted, pair := make([]int64, len(chain.client.auctions)), make([]bool, len(chain.client.auctions)), make([]int64, len(chain.markets))
		var held int64
		open := false
		for _, offer := range listings[c] {
			if offer.Status != "SUBMITTED" && offer.Status != "ACCEPTED" {
				continue
			}
			value, _ := strconv.ParseInt(offer.Amount, 10, 64)
			index := int(offer.AuctionId) - 1
			amount[index], accepted[index] = value, offer.Status == "ACCEPTED"
			held += value
			pair[chain.market[index]] += value
			open = open || offer.Status == "SUBMITTED"
		}
		st.held, st.open = append(st.held, held), append(st.open, open)
		st.amount, st.accepted, st.pair = append(st.amount, amount), append(st.accepted, accepted), append(st.pair, pair)
	}
	return st
}

// room is the cash chain c can still promise, by the ledger of docs/THREEF-BASE-PLAN.md: Ethereum
// has what it can fund less what the other chain's offers take beyond its own cash; the other chain
// has its own cash plus what Ethereum's offers leave.
func (sc *planScenario) room(st planState, c int) int64 {
	if len(sc.chains) == 1 {
		return sc.fundable - st.held[0]
	}
	if c == 0 {
		return max(0, sc.fundable-max(0, st.held[1]-sc.local)) - st.held[0]
	}
	return max(0, sc.local+sc.fundable-st.held[0]) - st.held[1]
}

// overLimits names a limit the open offers break, "" when they keep every one.
func (sc *planScenario) overLimits(st planState) string {
	for c, chain := range sc.chains {
		if st.open[c] && sc.room(st, c) < 0 {
			return fmt.Sprintf("chain %d promises %d more than its cash", c, -sc.room(st, c))
		}
		openIn := make([]bool, len(chain.markets))
		for i, amount := range st.amount[c] {
			m := chain.markets[chain.market[i]]
			if amount > 0 && !st.accepted[c][i] {
				openIn[chain.market[i]] = true
				if amount > m.MaxPrincipal.Int64() {
					return fmt.Sprintf("chain %d auction %d holds %d above the mint cap %s", c, i+1, amount, m.MaxPrincipal)
				}
			}
		}
		for i, m := range chain.markets {
			if openIn[i] && st.pair[c][i] > m.Budget.Int64() {
				return fmt.Sprintf("chain %d market %d promises %d of a budget of %s", c, i, st.pair[c][i], m.Budget)
			}
		}
	}
	return ""
}

// planTurn is when the plan sizes an auction: open offers solving within the lock first, then solve
// starts still ahead, then none, then those already solving; ties by solve start, auction, chain.
type planTurn struct {
	group          int
	start          time.Time
	auction, chain int
}

func (sc *planScenario) turn(st planState, c, a int) planTurn {
	start, _ := time.Parse(time.RFC3339, sc.chains[c].client.auctions[a].GetSolveStartTime())
	turn := planTurn{group: 3, start: start, auction: a, chain: c}
	switch {
	case sc.locked(st, c, a):
		turn.group = 0
	case start.After(planNow):
		turn.group = 1
	case start.IsZero():
		turn.group = 2
	}
	return turn
}

// locked reports an open offer the plan leaves as it is: its auction solves within 5 minutes.
func (sc *planScenario) locked(st planState, c, a int) bool {
	start, _ := time.Parse(time.RFC3339, sc.chains[c].client.auctions[a].GetSolveStartTime())
	return st.amount[c][a] > 0 && !st.accepted[c][a] && !start.IsZero() && !start.After(planNow.Add(5*time.Minute))
}

func (x planTurn) before(y planTurn) bool {
	switch {
	case x.group != y.group:
		return x.group < y.group
	case !x.start.Equal(y.start):
		return x.start.Before(y.start)
	case x.auction != y.auction:
		return x.auction < y.auction
	}
	return x.chain < y.chain
}

// starved names an open offer that keeps cash an auction sized before it could still use, "" when
// there is none.
func (sc *planScenario) starved(st planState) string {
	for c, chain := range sc.chains {
		for a := range chain.client.auctions {
			m := chain.markets[chain.market[a]]
			requested, _ := requestedAmount(chain.client.auctions[a])
			held := st.amount[c][a]
			lacks := min(requested.Int64(), m.MaxPrincipal.Int64(), held+m.Budget.Int64()-st.pair[c][chain.market[a]]) - held
			if st.accepted[c][a] || lacks <= 0 || sc.locked(st, c, a) {
				continue
			}
			for d, other := range sc.chains {
				// Cash on the other chain reaches Ethereum only beyond what is already there.
				if c == 0 && d == 1 && st.held[1] <= sc.local {
					continue
				}
				for b := range other.client.auctions {
					if st.amount[d][b] > 0 && !st.accepted[d][b] && sc.turn(st, c, a).before(sc.turn(st, d, b)) {
						return fmt.Sprintf("chain %d auction %d lacks %d while chain %d auction %d, sized after it, holds %d", c, a+1, lacks, d, b+1, st.amount[d][b])
					}
				}
			}
		}
	}
	return ""
}

// pass runs one offer pass over every chain, as the workflow does, and lists what it changed. full
// reports that it got past maintenance and sized everything.
func (sc *planScenario) pass(t *testing.T) (changed, full bool, err error) {
	t.Helper()
	cancelled, created := make([]int, len(sc.chains)), make([]int, len(sc.chains))
	listings := make([][]threef.OfferDto, len(sc.chains))
	for c, chain := range sc.chains {
		cancelled[c], created[c] = len(chain.client.cancelled), len(chain.client.created)
		listings[c] = chain.client.offers
	}
	before := sc.state(listings)
	token := sc.chains[0].markets[0].Asset
	reserved := map[common.Address]*big.Int{}
	var remote chainCash
	if len(sc.chains) == 2 {
		reserved[token] = big.NewInt(before.held[0])
		remote = chainCash{token: token, asset: sc.chains[1].markets[0].Asset, cash: remoteCash{Manager: big.NewInt(sc.local), Transit: new(big.Int), Committed: big.NewInt(before.held[1])}, fundable: big.NewInt(sc.fundable)}
	}
	ethereum, remotes := sharedCash(reserved, []chainCash{remote})
	books := make([]*offerBook, len(sc.chains))
	for c, chain := range sc.chains {
		hook, given := ethereum, sc.fundable
		held := func(asset common.Address) *big.Int { return reserved[asset] }
		if c == 1 {
			hook, given = remotes[0], sc.local
			held = func(common.Address) *big.Int { return remote.cash.Committed }
		}
		markets := make([]offerMarket, len(chain.markets))
		for i, m := range chain.markets {
			m.LiveCash = func() *big.Int {
				cash, _ := hook(mintMarket{Asset: m.Asset}, big.NewInt(given))
				return cash
			}
			m.AvailableCash = m.LiveCash()
			markets[i] = m
		}
		books[c] = &offerBook{bot: chain.bot, account: markets[0].Account, chainID: markets[0].ChainID, markets: markets, auctions: chain.client.auctions, offers: chain.client.offers, held: held}
		// Every bid and re-post goes out on cash that is free by then: withdrawals went first.
		chain.client.beforeCreate = func(posted threef.CreateOfferDto) {
			now := make([][]threef.OfferDto, len(sc.chains))
			for d, other := range sc.chains {
				now[d] = other.listed(cancelled[d], created[d])
			}
			was := sc.state(now).amount[c][int(posted.AuctionId)-1]
			amount, _ := strconv.ParseInt(posted.Amount, 10, 64)
			sent := append(now[c][:len(now[c]):len(now[c])], threef.OfferDto{AuctionId: posted.AuctionId, Status: "SUBMITTED", Amount: strconv.FormatInt(amount-was, 10)})
			now[c] = sent
			after := sc.state(now)
			after.amount[c][int(posted.AuctionId)-1] = amount
			if problem := sc.overLimits(after); amount > was && problem != "" {
				t.Fatalf("%s\nraising chain %d auction %v from %d to %d: %s", sc.text.String(), c, posted.AuctionId, was, amount, problem)
			}
		}
	}
	if changed, err = runOffers(t.Context(), books, false); err == nil && !changed {
		changed, err = runOffers(t.Context(), books, true)
		full = true
	}
	for c, chain := range sc.chains {
		listings[c] = chain.listed(cancelled[c], created[c])
		chain.client.offers = listings[c]
	}
	after := sc.state(listings)
	// An offer gives cash up only when its limits were broken or an auction sized before it gained,
	// and one about to solve changes only when its limits were broken.
	broken := sc.overLimits(before) != ""
	for c := range sc.chains {
		for b, amount := range after.amount[c] {
			if sc.locked(before, c, b) && amount != before.amount[c][b] && !broken {
				t.Fatalf("%s\nchain %d auction %d, about to solve, went from %d to %d", sc.text.String(), c, b+1, before.amount[c][b], amount)
			}
			if amount >= before.amount[c][b] {
				continue
			}
			justified := broken
			for d := range sc.chains {
				for a := range after.amount[d] {
					justified = justified || after.amount[d][a] > before.amount[d][a] && sc.turn(before, d, a).before(sc.turn(before, c, b))
				}
			}
			if !justified {
				t.Fatalf("%s\nchain %d auction %d went from %d to %d for nothing sized before it", sc.text.String(), c, b+1, before.amount[c][b], amount)
			}
		}
	}
	if problem := sc.overLimits(after); problem != "" {
		t.Fatalf("%s\nafter a pass: %s", sc.text.String(), problem)
	}
	return changed, full, err
}

// Random books, on one chain or two sharing a ledger, keep the plan's promises: open offers never
// break their cash, budget or mint cap, cash is taken back before it is offered again, an offer
// gives up only what an auction sized before it or a broken limit takes, one about to solve is left
// as it is, and one full pass settles everything: no auction lacks cash that an offer sized after
// it still holds, and the next pass has nothing to change.
func TestPlanKeepsItsPromisesOnRandomBooks(t *testing.T) {
	r := rand.New(rand.NewSource(1022)) //nolint:gosec // Seeded on purpose: the cases must repeat.
	for range 1500 {
		sc := randomPlanScenario(r)
		// A pass that only withdraws what broke a limit is followed by the full one.
		changed, full, err := sc.pass(t)
		if err == nil && !full {
			changed, full, err = sc.pass(t)
		}
		if err != nil || !full {
			t.Fatalf("%s\nfull %t err %v", sc.text.String(), full, err)
		}
		listings := make([][]threef.OfferDto, len(sc.chains))
		for c, chain := range sc.chains {
			listings[c] = chain.client.offers
		}
		if problem := sc.starved(sc.state(listings)); problem != "" {
			t.Fatalf("%s\nsettled with %s", sc.text.String(), problem)
		}
		if !changed {
			continue
		}
		if changed, _, err = sc.pass(t); err != nil || changed {
			t.Fatalf("%s\nthe pass after a full one changed offers again (err %v)", sc.text.String(), err)
		}
	}
}
