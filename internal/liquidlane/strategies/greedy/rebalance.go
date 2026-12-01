package greedy

import (
	"math/big"
	"sort"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
)

// The fallback visits at most this many candidate choices after a strict greedy miss.
const splitSearchBudget = 1024

type inputOption struct {
	candidate liquidlane.QuoteCandidate
	minimum   *big.Int
}

func (a allocator) rebalanceInput(amount *big.Int, limit int) *allocationResult {
	limit = min(limit, len(a.sources))
	if limit < 2 || !a.hasInputFloor() {
		return nil
	}
	options := make([][]inputOption, 0, len(a.sources))
	one := big.NewInt(1)
	for _, source := range a.sources {
		group := make([]inputOption, 0, len(source.alternatives))
		for _, candidate := range source.alternatives {
			first := candidate.AmountInFor(one)
			if candidate.MinAmountIn != nil && candidate.MinAmountIn.Cmp(first) > 0 {
				first = candidate.MinAmountIn
			}
			if candidate.ContainsInput(first) && first.Cmp(amount) <= 0 {
				group = append(group, inputOption{candidate, first})
			}
		}
		if len(group) > 0 {
			sort.Slice(group, func(i, j int) bool { return better(group[i].candidate, group[j].candidate) })
			options = append(options, group)
		}
	}
	search := splitSearch{amount: amount, limit: limit, remaining: splitSearchBudget}
	plan := search.pick(options, nil, new(big.Int), new(big.Int))
	if len(plan) == 0 {
		return nil
	}
	// Give excess input to the higher rates first, above each selected lower bound.
	sort.Slice(plan, func(i, j int) bool { return better(plan[i].candidate, plan[j].candidate) })
	excess := liquidlane.CloneBig(amount)
	for _, option := range plan {
		excess.Sub(excess, option.minimum)
	}
	result := newAllocationResult(amount)
	for _, option := range plan {
		room := new(big.Int).Sub(option.candidate.MaxAmountIn, option.minimum)
		extra := minBig(room, excess)
		input := new(big.Int).Add(option.minimum, extra)
		leg := (legDemand{remaining: input, required: input}).size(option.candidate)
		if leg.AmountIn == nil {
			return nil
		}
		result.add(leg, leg.AmountIn)
		excess.Sub(excess, extra)
	}
	return &result
}

func (a allocator) hasInputFloor() bool {
	for _, source := range a.sources {
		for _, candidate := range source.alternatives {
			if candidate.MinAmountIn != nil {
				return true
			}
		}
	}
	return false
}

type splitSearch struct {
	amount    *big.Int
	limit     int
	remaining int
}

// Each route contributes at most one interval. Any integer between the summed
// minimum and maximum is attainable without changing the selected routes.
func (s *splitSearch) pick(options [][]inputOption, plan []inputOption, minimum, maximum *big.Int) []inputOption {
	if maximum.Cmp(s.amount) >= 0 {
		return plan
	}
	if len(plan) == s.limit {
		return nil
	}
	for i, group := range options {
		for _, option := range group {
			if s.remaining == 0 {
				return nil
			}
			s.remaining--
			lower := new(big.Int).Add(minimum, option.minimum)
			if lower.Cmp(s.amount) > 0 {
				continue
			}
			upper := new(big.Int).Add(maximum, option.candidate.MaxAmountIn)
			match := s.pick(options[i+1:], append(plan, option), lower, upper)
			if match != nil {
				return match
			}
		}
	}
	return nil
}
