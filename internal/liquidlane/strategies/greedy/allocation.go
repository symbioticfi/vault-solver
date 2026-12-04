// Package greedy contains the greedy LiquidLane quote and fill strategy shared
// by protocol-specific solver strategies.
package greedy

import (
	"math/big"
	"sort"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/strategies"
)

// allocationResult describes the allocated prefix of an exact-input request.
type allocationResult struct {
	Allocations    []strategies.QuoteAllocation
	TotalAmountIn  *big.Int
	TotalAmountOut *big.Int
	Remaining      *big.Int
}

// allocator is an immutable, normalized set of priced LiquidLane routes.
type allocator struct {
	sources []source
}

func (r *allocationResult) add(leg strategies.QuoteAllocation, progress *big.Int) {
	r.Allocations = append(r.Allocations, leg)
	r.TotalAmountIn.Add(r.TotalAmountIn, leg.AmountIn)
	r.TotalAmountOut.Add(r.TotalAmountOut, leg.AmountOut)
	r.Remaining.Sub(r.Remaining, progress)
}

func newAllocator(candidates []liquidlane.QuoteCandidate) allocator {
	return allocator{sources: buildSources(candidates)}
}

type allocationRequest struct {
	amount, minInput *big.Int
	maxRoutes        int
	exactOutput      bool
	inputPolicy      strategies.UncoveredInputPolicy
}

func (a allocator) allocate(request allocationRequest) allocationResult {
	result := newAllocationResult(request.amount)
	if result.Remaining.Sign() <= 0 || request.maxRoutes <= 0 {
		return result
	}
	limit := min(request.maxRoutes, len(a.sources))
	result.Allocations = make([]strategies.QuoteAllocation, 0, limit)
	used := make(map[liquidlane.RouteID]bool, limit)
	for result.Remaining.Sign() > 0 && len(result.Allocations) < limit {
		demand := legDemand{remaining: result.Remaining, exactOutput: request.exactOutput}
		if request.minInput != nil {
			demand.inputFloor = new(big.Int).Sub(request.minInput, result.TotalAmountIn)
		}
		if len(result.Allocations) == limit-1 && request.inputPolicy == strategies.RejectUncoveredInput {
			demand.required = result.Remaining
		}
		leg := a.bestLeg(used, demand)
		if leg.AmountIn == nil {
			break
		}
		result.add(leg, demand.progress(leg))
		used[leg.Candidate.Route.ID] = true
	}
	return result
}

type legDemand struct {
	remaining, required, inputFloor *big.Int
	exactOutput                     bool
}

func (d legDemand) progress(leg strategies.QuoteAllocation) *big.Int {
	if !d.exactOutput {
		return leg.AmountIn
	}
	if leg.AmountOut.Cmp(d.remaining) > 0 {
		return d.remaining
	}
	return leg.AmountOut
}

func (d legDemand) size(candidate liquidlane.QuoteCandidate) strategies.QuoteAllocation {
	var amountIn *big.Int
	if d.exactOutput {
		// A final leg must cover the entire remainder. Invert it directly
		// and let ContainsInput check the input cap below.
		wanted := d.remaining
		if d.required == nil {
			wanted = minBig(wanted, output(candidate, candidate.MaxAmountIn))
		} else if candidate.MaxAmountOut.Cmp(wanted) < 0 {
			return strategies.QuoteAllocation{}
		}
		amountIn = candidate.AmountInFor(wanted)
		if candidate.MinAmountIn != nil && amountIn.Cmp(candidate.MinAmountIn) < 0 {
			amountIn.Set(candidate.MinAmountIn)
		}
		if d.inputFloor != nil && wanted.Cmp(d.remaining) == 0 && amountIn.Cmp(d.inputFloor) < 0 {
			amountIn.Set(d.inputFloor)
		}
	} else {
		amountIn = minBig(d.remaining, candidate.MaxAmountIn)
	}
	if !candidate.ContainsInput(amountIn) {
		return strategies.QuoteAllocation{}
	}
	leg := strategies.QuoteAllocation{Candidate: candidate, AmountIn: amountIn, AmountOut: output(candidate, amountIn)}
	if leg.AmountOut.Sign() <= 0 || (d.required != nil && d.progress(leg).Cmp(d.required) < 0) {
		return strategies.QuoteAllocation{}
	}
	return leg
}

func (a allocator) bestLeg(used map[liquidlane.RouteID]bool, demand legDemand) strategies.QuoteAllocation {
	var best strategies.QuoteAllocation
	for _, item := range a.sources {
		// Sources are sorted by their highest rate. Only the final exact-output
		// slot ranks by required input first (floors and rounding can reverse rates).
		if best.AmountIn != nil && !demand.ranksByInput() &&
			item.bestRate.Cmp(best.Candidate.Rate) < 0 {
			break
		}
		if used[item.id] {
			continue
		}
		var choice strategies.QuoteAllocation
		for _, candidate := range item.alternatives {
			leg := demand.size(candidate)
			if leg.AmountIn == nil {
				continue
			}
			if choice.AmountIn == nil || demand.betterAlternative(leg, choice) {
				choice = leg
			}
		}
		if choice.AmountIn == nil {
			continue
		}
		if best.AmountIn == nil || demand.betterRoute(choice, best) {
			best = choice
		}
	}
	return best
}

func (d legDemand) betterAlternative(left, right strategies.QuoteAllocation) bool {
	// Alternatives spend the same physical route, so use the one that covers
	// the most of the request, with the smallest input for that exact output.
	if cmp := d.progress(left).Cmp(d.progress(right)); cmp != 0 {
		return cmp > 0
	}
	if d.exactOutput {
		if cmp := left.AmountIn.Cmp(right.AmountIn); cmp != 0 {
			return cmp < 0
		}
	}
	return better(left.Candidate, right.Candidate)
}

func (d legDemand) betterRoute(left, right strategies.QuoteAllocation) bool {
	if d.ranksByInput() {
		if cmp := left.AmountIn.Cmp(right.AmountIn); cmp != 0 {
			return cmp < 0
		}
	}
	return better(left.Candidate, right.Candidate)
}

func (d legDemand) ranksByInput() bool { return d.exactOutput && d.required != nil }

func newAllocationResult(remaining *big.Int) allocationResult {
	result := allocationResult{
		TotalAmountIn: new(big.Int), TotalAmountOut: new(big.Int), Remaining: new(big.Int),
	}
	if remaining != nil {
		result.Remaining.Set(remaining)
	}
	return result
}

type source struct {
	id           liquidlane.RouteID
	alternatives []liquidlane.QuoteCandidate
	maxInput     *big.Int
	bestRate     *big.Int
}

func buildSources(candidates []liquidlane.QuoteCandidate) []source {
	bySource := make(map[liquidlane.RouteID][]liquidlane.QuoteCandidate)
	for i, candidate := range candidates {
		if !validCandidate(candidate) {
			continue
		}
		group := bySource[candidate.Route.ID]
		if len(group) == 0 {
			// Borrow this immutable candidate. Cap the view so a second
			// alternative always appends into its own backing array.
			group = candidates[i : i+1 : i+1]
		} else {
			group = append(group, candidate)
		}
		bySource[candidate.Route.ID] = group
	}

	sources := make([]source, 0, len(bySource))
	for sourceID, group := range bySource {
		item := source{
			id: sourceID, alternatives: group,
			maxInput: group[0].MaxAmountIn, bestRate: group[0].Rate,
		}
		for _, candidate := range group[1:] {
			if candidate.MaxAmountIn.Cmp(item.maxInput) > 0 {
				item.maxInput = candidate.MaxAmountIn
			}
			if candidate.Rate.Cmp(item.bestRate) > 0 {
				item.bestRate = candidate.Rate
			}
		}
		sources = append(sources, item)
	}
	sort.Slice(sources, func(i, j int) bool {
		if cmp := sources[i].bestRate.Cmp(sources[j].bestRate); cmp != 0 {
			return cmp > 0
		}
		if cmp := sources[i].maxInput.Cmp(sources[j].maxInput); cmp != 0 {
			return cmp > 0
		}
		return sources[i].id < sources[j].id
	})
	return sources
}

func validCandidate(candidate liquidlane.QuoteCandidate) bool {
	return candidate.ID != "" && candidate.Route.ID != "" &&
		candidate.Rate != nil && candidate.Rate.Sign() > 0 &&
		candidate.MaxAmountIn != nil && candidate.ContainsInput(candidate.MaxAmountIn) &&
		candidate.MaxAmountOut != nil && candidate.MaxAmountOut.Sign() > 0
}

func better(left, right liquidlane.QuoteCandidate) bool {
	if cmp := left.Rate.Cmp(right.Rate); cmp != 0 {
		return cmp > 0
	}
	if cmp := left.MaxAmountIn.Cmp(right.MaxAmountIn); cmp != 0 {
		return cmp > 0
	}
	leftDirect := left.DiscountID == nil
	rightDirect := right.DiscountID == nil
	if leftDirect != rightDirect {
		return leftDirect
	}
	if left.ValidUntil.IsZero() != right.ValidUntil.IsZero() {
		return left.ValidUntil.IsZero()
	}
	if !left.ValidUntil.Equal(right.ValidUntil) {
		return left.ValidUntil.After(right.ValidUntil)
	}
	return left.ID < right.ID
}

func output(candidate liquidlane.QuoteCandidate, amountIn *big.Int) *big.Int {
	amountOut := candidate.AmountOutFor(amountIn)
	if amountOut.Cmp(candidate.MaxAmountOut) > 0 {
		return liquidlane.CloneBig(candidate.MaxAmountOut)
	}
	return amountOut
}
