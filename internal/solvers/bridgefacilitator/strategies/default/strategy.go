package defaultstrategy

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"slices"
	"sort"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/symbioticfi/vault-solver/internal/parse"
	"github.com/symbioticfi/vault-solver/internal/solver"
	"github.com/symbioticfi/vault-solver/internal/solvers/bridgefacilitator/strategies"
	"github.com/symbioticfi/vault-solver/internal/solvers/bridgefacilitator/strategies/types"
	threefrates "github.com/symbioticfi/vault-solver/internal/threef"
)

const Name = "default"

// defaultSolveStartLock leaves an open offer as it is in the last 5 minutes before its auction
// solves: a re-post then could race the solve.
const defaultSolveStartLock = 5 * time.Minute

type Config struct {
	// SolveStartLock is how long before its auction's solve start an open offer stops being resized.
	SolveStartLock string `yaml:"solveStartLock"`
}

type Strategy struct {
	lock time.Duration
}

//nolint:gochecknoinits // solver-local strategy self-registration mirrors solver registration.
func init() {
	strategies.Register(Name, NewFromConfig)
}

func NewFromConfig(raw yaml.Node, _ strategies.Deps) (types.Strategy, error) {
	var cfg Config
	if err := decodeConfig(raw, &cfg); err != nil {
		return nil, err
	}
	lock, err := parse.Duration(cfg.SolveStartLock, defaultSolveStartLock, "solveStartLock")
	if err != nil {
		return nil, err
	}
	return &Strategy{lock: lock}, nil
}

func New() *Strategy {
	return &Strategy{lock: defaultSolveStartLock}
}

func decodeConfig(node yaml.Node, out any) error {
	if node.Kind == 0 {
		node = yaml.Node{Kind: yaml.MappingNode}
	}
	return solver.DecodeStrict(node, out)
}

func (s *Strategy) DecideOffers(
	_ context.Context,
	input types.OfferInput,
) (types.OfferOutput, error) {
	states := make([]*adapterState, 0, len(input.Adapters))
	for i := range input.Adapters {
		states = append(states, &adapterState{snapshot: input.Adapters[i], committed: new(big.Int)})
	}

	live := make(map[liveKey]liveOffer, len(input.LiveOffers))
	for _, l := range input.LiveOffers {
		live[liveKey{l.AdapterID, l.AuctionID}] = liveOffer{cloneBig(l.Principal), cloneBig(l.ExpectedReturn), l.Open}
		for _, st := range states {
			if st.snapshot.ID != l.AdapterID {
				continue
			}
			st.opened++
			if l.Principal == nil || l.Principal.Sign() < 0 {
				// Missing commitment size cannot authorize additional use of this adapter.
				st.committed, st.unknown = cloneBig(st.snapshot.Fundable), true
			} else if st.committed != nil {
				st.committed.Add(st.committed, l.Principal)
			}
		}
	}

	now := input.Now
	var out types.OfferOutput
	order := make([]types.AuctionSnapshot, 0, len(input.Auctions))
	for _, auction := range input.Auctions {
		if requested := auction.AmountRequested; requested == nil || requested.Sign() <= 0 {
			out.Skips = append(out.Skips, types.OfferSkip{AuctionID: auction.AuctionID,
				Reason: fmt.Sprintf("amountRequested %v is not positive", requested)})
			continue
		}
		order = append(order, auction)
	}
	// Auctions are sized by solve start, earliest first, as if no open offer were listed, and each
	// adapter reserves what one gets before the next is sized. Equal solve starts go by auction ID:
	// an order that never changes cannot move liquidity back and forth.
	slices.SortStableFunc(order, func(a, b types.AuctionSnapshot) int {
		return cmp.Or(threefrates.CompareSolve(a.SolveStart, b.SolveStart, now), cmp.Compare(a.AuctionID, b.AuctionID))
	})
	// An open offer about to solve is left as it is: it keeps what it holds, like an accepted one.
	locked := func(auction types.AuctionSnapshot) bool {
		return threefrates.Locked(auction.SolveStart, now, s.lock)
	}
	// movable is the principal of the adapter's open offer on the auction when the plan may resize
	// it, nil otherwise.
	movable := func(st *adapterState, auction types.AuctionSnapshot) *big.Int {
		held := live[liveKey{st.snapshot.ID, auction.AuctionID}]
		if !held.open || st.unknown || locked(auction) || auction.DepositAsset != st.snapshot.Collateral {
			return nil
		}
		return held.principal
	}
	// Such an offer gives its liquidity and its request slot back until its auction is sized.
	for _, auction := range order {
		for _, st := range states {
			if held := movable(st, auction); held != nil {
				st.committed.Sub(st.committed, held)
				st.opened--
			}
		}
	}

	// shrunk are the re-posts that give liquidity up, rest every other offer.
	var shrunk, rest []types.OfferExecution
	for _, auction := range order {
		requested := auction.AmountRequested
		// Adapters are independent makers: each offers the full request within its own capacity,
		// regardless of what other adapters bid in this pass or already hold on the auction. An
		// adapter's open offer is re-posted when more fits or its price is stale, and gives
		// liquidity up only to an auction sized before it.
		for _, st := range states {
			if movable(st, auction) != nil {
				st.opened++ // its turn: the slot is its own again if one is left
			}
		}
		ranked, skips := rankEligibleAdapters(auction, states, live)
		out.Skips = append(out.Skips, skips...)
		for _, c := range ranked {
			st, held := c.st, c.held
			skip := func(format string, args ...any) {
				out.Skips = append(out.Skips, types.OfferSkip{AuctionID: auction.AuctionID, AdapterID: st.snapshot.ID,
					Reason: fmt.Sprintf(format, args...)})
			}
			if held != nil && locked(auction) {
				skip("open offer (principal %s) is left as it is: its auction solves within %s", held, s.lock)
				continue
			}
			capacity, noCapacity := st.capacity(held)
			// An offer gives liquidity or its slot up only when an auction sized before it took
			// some: liquidity reading short or a lowered limit never reduces it by itself.
			_, full := st.inFlight(held)
			displaced := held != nil && (st.took && st.room().Cmp(held) < 0 || st.bid && full)
			principal := minBig(capacity, requested)
			if held != nil && !displaced && principal.Cmp(held) < 0 {
				principal = cloneBig(held)
			}
			var problem string
			var expectedReturn *big.Int
			switch {
			case principal.Sign() <= 0:
				problem = noCapacity
			case st.belowMinAssets(principal):
				problem = fmt.Sprintf("principal %s is below minAssets %s", principal, st.snapshot.MinAssets)
			default:
				var err error
				if expectedReturn, err = offerReturn(principal, st.snapshot.MinYieldPpm, auction); err != nil {
					problem = fmt.Sprintf("principal %s cannot be priced: %v", principal, err)
				}
			}
			switch {
			case problem != "" && displaced:
				out.Cancels = append(out.Cancels, types.OfferCancel{AuctionID: auction.AuctionID, Maker: st.snapshot.Adapter,
					Reason: fmt.Sprintf("auctions solving earlier leave nothing to offer it: %s", problem)})
				st.opened--
				continue
			case problem != "":
				skip("%s", problem)
			case held != nil && !c.stale(principal, expectedReturn, st.snapshot.MinYieldPpm, auction):
				skip("open offer (principal %s, return %v) already matches target (principal %s, return %s)",
					held, c.heldReturn, principal, expectedReturn)
			default:
				offer := types.OfferExecution{AuctionID: auction.AuctionID, Request: auction.Request,
					Maker: st.snapshot.Adapter, Principal: principal, ExpectedReturn: expectedReturn}
				st.took = st.took || held == nil || principal.Cmp(held) > 0
				st.committed.Add(st.committed, principal)
				switch {
				case held == nil:
					st.opened++
					st.bid = true
					rest = append(rest, offer)
				case displaced:
					offer.Reason = fmt.Sprintf("auctions solving earlier take %s of the %s it holds", new(big.Int).Sub(held, principal), held)
					shrunk = append(shrunk, offer)
				default:
					rest = append(rest, offer)
				}
				continue
			}
			if held != nil && !st.unknown {
				st.committed.Add(st.committed, held) // the open offer stays as listed
			}
		}
	}
	// The plan lists what gives liquidity up first, the auction solving last leading and one with
	// no solve start before all, then every other offer in API order.
	position := make(map[int64]int, len(input.Auctions))
	gives := slices.Clone(input.Auctions)
	slices.SortStableFunc(gives, func(a, b types.AuctionSnapshot) int {
		if a.SolveStart.IsZero() != b.SolveStart.IsZero() {
			if a.SolveStart.IsZero() {
				return -1
			}
			return 1
		}
		return b.SolveStart.Compare(a.SolveStart)
	})
	giving := make(map[int64]int, len(gives))
	for i := range gives {
		position[input.Auctions[i].AuctionID], giving[gives[i].AuctionID] = i, i
	}
	slices.SortStableFunc(out.Cancels, func(a, b types.OfferCancel) int { return cmp.Compare(giving[a.AuctionID], giving[b.AuctionID]) })
	slices.SortStableFunc(shrunk, func(a, b types.OfferExecution) int { return cmp.Compare(giving[a.AuctionID], giving[b.AuctionID]) })
	slices.SortStableFunc(rest, func(a, b types.OfferExecution) int { return cmp.Compare(position[a.AuctionID], position[b.AuctionID]) })
	out.Offers = append(shrunk, rest...)
	return out, nil
}

// liveKey identifies an adapter's live offer on a given auction.
type liveKey struct {
	adapterID string
	auctionID int64
}

// liveOffer is what an adapter already holds on an auction. A nil principal is an offer of unknown
// size; open means 3F has not accepted it yet, so a re-post replaces it.
type liveOffer struct {
	principal, expectedReturn *big.Int
	open                      bool
}

// candidate is an adapter eligible to offer on an auction; held and heldReturn are the terms of its
// open offer on that auction, nil when it has none.
type candidate struct {
	st               *adapterState
	held, heldReturn *big.Int
}

// stale reports whether the adapter would post different terms now: another principal, or the open
// offer's price fails the current adapter/auction bounds or sits above the current target.
func (c candidate) stale(principal, target, floor *big.Int, auction types.AuctionSnapshot) bool {
	if principal.Cmp(c.held) != 0 {
		return true
	}
	return c.heldReturn != nil && (types.ValidateYield(c.heldReturn, c.held, floor, auction.MaxRateBps, auction.RateBasisSeconds) != nil || c.heldReturn.Cmp(target) > 0)
}

// rankEligibleAdapters filters adapters eligible to offer on the auction (matching collateral, and no
// live offer on it unless that offer is open and of known size) and orders them by available capacity,
// largest first, with a skip for each adapter it filters out. Capacity is computed once per adapter
// (not inside the comparator).
func rankEligibleAdapters(
	auction types.AuctionSnapshot,
	order []*adapterState,
	live map[liveKey]liveOffer,
) ([]candidate, []types.OfferSkip) {
	type scored struct {
		candidate

		capacity *big.Int
	}
	eligible := make([]scored, 0, len(order))
	var skips []types.OfferSkip
	skip := func(st *adapterState, reason string) {
		skips = append(skips, types.OfferSkip{AuctionID: auction.AuctionID, AdapterID: st.snapshot.ID, Reason: reason})
	}
	for _, st := range order {
		if auction.DepositAsset != st.snapshot.Collateral {
			skip(st, fmt.Sprintf("collateral %s does not match deposit asset %s", st.snapshot.Collateral.Hex(), auction.DepositAsset.Hex()))
			continue
		}
		l, holds := live[liveKey{st.snapshot.ID, auction.AuctionID}]
		switch {
		case holds && l.principal == nil:
			skip(st, "live offer has unknown principal")
			continue
		case holds && !l.open:
			skip(st, fmt.Sprintf("live offer (principal %s) is already accepted", l.principal))
			continue
		}
		capacity, _ := st.capacity(l.principal)
		eligible = append(eligible, scored{candidate{st, l.principal, l.expectedReturn}, capacity})
	}
	sort.SliceStable(eligible, func(i, j int) bool {
		return eligible[i].capacity.Cmp(eligible[j].capacity) > 0
	})
	ranked := make([]candidate, len(eligible))
	for i := range eligible {
		ranked[i] = eligible[i].candidate
	}
	return ranked, skips
}

type adapterState struct {
	snapshot  types.AdapterSnapshot
	committed *big.Int
	opened    int
	// unknown marks a live offer of unknown size: the adapter's budget cannot be worked out.
	unknown bool
	// took reports that an auction sized so far got a new or larger offer, bid that one got a new
	// offer, which takes a request slot.
	took, bid bool
}

// room is the adapter's uncommitted liquidity. An open offer being sized is not committed.
func (s *adapterState) room() *big.Int {
	return new(big.Int).Sub(s.snapshot.Fundable, s.committed)
}

// inFlight counts the adapter's requests and offers other than held, the live offer being sized,
// and reports whether they reach maxConcurrent.
func (s *adapterState) inFlight(held *big.Int) (count int, full bool) {
	count = s.snapshot.OpenCount + s.opened
	if held != nil {
		count--
	}
	return count, s.snapshot.MaxConcurrent > 0 && count >= s.snapshot.MaxConcurrent
}

// unsizable names why the adapter cannot size an offer at all right now, as opposed to its liquidity
// and limits leaving nothing. held is the live offer being sized; its slot counts as available.
func (s *adapterState) unsizable(held *big.Int) string {
	inFlight, full := s.inFlight(held)
	switch {
	case full:
		return fmt.Sprintf("%d offers in flight reach maxConcurrent %d", inFlight, s.snapshot.MaxConcurrent)
	case s.snapshot.Fundable == nil:
		return "fundable liquidity is unknown"
	case s.unknown:
		return "a live offer of the adapter has unknown principal"
	}
	return ""
}

// capacity is the max principal this adapter can fund for one request: the smaller of its
// per-request ceiling (min(fundable, maxAssets); maxAssets 0 ⇒ reject-all) and its uncommitted
// liquidity, gated by the concurrency and min-request-size limits. held is the open offer the
// request would replace: its slot counts as available. A zero capacity comes with the reason
// naming the limit that produced it.
func (s *adapterState) capacity(held *big.Int) (capacity *big.Int, reason string) {
	if reason = s.unsizable(held); reason != "" {
		return new(big.Int), reason
	}
	budget := s.room()
	ceiling := new(big.Int).Set(s.snapshot.Fundable)
	if s.snapshot.MaxAssets != nil {
		ceiling = minBig(ceiling, s.snapshot.MaxAssets) // always-active ceiling; 0 ⇒ no bid
	}
	switch {
	case ceiling.Sign() <= 0:
		return new(big.Int), fmt.Sprintf("per-request ceiling is %s (fundable %s, maxAssets %v)", ceiling, s.snapshot.Fundable, s.snapshot.MaxAssets)
	case s.snapshot.MinAssets != nil && ceiling.Cmp(s.snapshot.MinAssets) < 0:
		return new(big.Int), fmt.Sprintf("per-request ceiling %s is below minAssets %s", ceiling, s.snapshot.MinAssets)
	case budget.Sign() <= 0:
		return new(big.Int), fmt.Sprintf("budget exhausted: fundable %s, committed %s", s.snapshot.Fundable, s.committed)
	}
	return minBig(ceiling, budget), ""
}

func (s *adapterState) belowMinAssets(amount *big.Int) bool {
	return s.snapshot.MinAssets != nil && s.snapshot.MinAssets.Sign() > 0 && amount.Cmp(s.snapshot.MinAssets) < 0
}

func minBig(a, b *big.Int) *big.Int {
	if a.Cmp(b) <= 0 {
		return new(big.Int).Set(a)
	}
	return new(big.Int).Set(b)
}

func cloneBig(n *big.Int) *big.Int {
	if n == nil {
		return nil
	}
	return new(big.Int).Set(n)
}

var _ types.Strategy = (*Strategy)(nil)

// offerReturn respects both floors, retaining the partial-consumption margin on the adapter floor.
// With no floor it uses the auction rate; an error means this principal cannot produce a valid paid offer.
func offerReturn(principal, floor *big.Int, auction types.AuctionSnapshot) (*big.Int, error) {
	maxRate, basis := auction.MaxRateBps, auction.RateBasisSeconds
	minimum, maximum, err := types.AuctionReturnBounds(principal, maxRate, basis)
	if err != nil {
		return nil, err
	}
	expectedReturn := types.OfferReturn(principal, floor, minimum, maximum)
	if err := types.ValidateYield(expectedReturn, principal, floor, maxRate, basis); err != nil {
		return nil, err
	}
	return expectedReturn, nil
}
