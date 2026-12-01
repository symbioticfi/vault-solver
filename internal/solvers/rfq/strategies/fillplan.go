package strategies

import (
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/strategies/types"
)

// FillPlanFromQuote maps a trusted RFQ decision onto current candidates and
// validates the structural invariants required by Executor calldata.
func FillPlanFromQuote(input types.QuoteInput, out types.QuoteOutput) (*types.FillPlan, error) {
	if out.Decision != types.DecisionQuote {
		return nil, errors.Errorf("invalid fill-plan decision %q", out.Decision)
	}
	if out.QuotedAmountOut == nil || out.QuotedAmountOut.Sign() <= 0 {
		return nil, errors.Errorf("quote output has invalid quotedAmountOut %v", out.QuotedAmountOut)
	}
	if len(out.Legs) == 0 {
		return nil, errors.New("quote output has no legs")
	}
	if input.RequireSingleRoute && len(out.Legs) != 1 {
		return nil, errors.Errorf("single-route input requires exactly one leg, got %d", len(out.Legs))
	}

	candidates, err := indexCandidates(input.Candidates)
	if err != nil {
		return nil, err
	}
	legs := make([]types.FillLeg, 0, len(out.Legs))
	sumIn := new(big.Int)
	sumOut := new(big.Int)
	seen := make(map[string]bool, len(out.Legs))
	usedRoutes := make(map[liquidlane.RouteID]bool, len(out.Legs))
	for i, leg := range out.Legs {
		candidate, err := validateLeg(input.TokenOut, candidates, seen, leg, i, input.RequireFullCoverage)
		if err != nil {
			return nil, err
		}
		if usedRoutes[candidate.Route.ID] {
			return nil, errors.Errorf("fill repeats physical route %q", candidate.Route.ID)
		}
		usedRoutes[candidate.Route.ID] = true
		sumIn.Add(sumIn, leg.AmountIn)
		sumOut.Add(sumOut, leg.AmountOut)
		legs = append(legs, types.FillLeg{
			Adapter:    candidate.Route.Adapter,
			AmountIn:   liquidlane.CloneBig(leg.AmountIn),
			AmountOut:  liquidlane.CloneBig(leg.AmountOut),
			MaxRate:    liquidlane.CloneBig(candidate.Rate),
			DiscountID: liquidlane.CloneHash(candidate.DiscountID),
		})
	}
	if input.AmountIn == nil || sumIn.Cmp(input.AmountIn) != 0 {
		return nil, errors.Errorf("strategy amountIn sum %s does not match request %v", sumIn, input.AmountIn)
	}
	if sumOut.Cmp(out.QuotedAmountOut) != 0 {
		return nil, errors.Errorf("strategy amountOut sum %s does not match quotedAmountOut %s", sumOut, out.QuotedAmountOut)
	}
	if input.RequiredAmountOut != nil && out.QuotedAmountOut.Cmp(input.RequiredAmountOut) < 0 {
		return nil, errors.Errorf("strategy output %s is below required amount out %s", out.QuotedAmountOut, input.RequiredAmountOut)
	}
	return &types.FillPlan{
		QuoteID:         input.QuoteID,
		RequestID:       input.RequestID,
		TokenIn:         input.TokenIn,
		TokenOut:        input.TokenOut,
		AmountIn:        liquidlane.CloneBig(input.AmountIn),
		QuotedAmountOut: liquidlane.CloneBig(out.QuotedAmountOut),
		Legs:            legs,
	}, nil
}

func indexCandidates(input []liquidlane.QuoteCandidate) (map[string]liquidlane.QuoteCandidate, error) {
	candidates := make(map[string]liquidlane.QuoteCandidate, len(input))
	for _, candidate := range input {
		if candidate.ID == "" {
			return nil, errors.New("candidate id is empty")
		}
		id := string(candidate.ID)
		if _, exists := candidates[id]; exists {
			return nil, errors.Errorf("duplicate candidate id %q", candidate.ID)
		}
		if candidate.Route.ID == "" || candidate.ID != liquidlane.NewCandidateID(candidate.Route, candidate.DiscountID) {
			return nil, errors.Errorf("candidate %q has invalid route", candidate.ID)
		}
		candidates[id] = candidate
	}
	return candidates, nil
}

func validateLeg(
	tokenOut common.Address,
	candidates map[string]liquidlane.QuoteCandidate,
	seen map[string]bool,
	leg types.QuoteLeg,
	index int,
	requireFullCoverage bool,
) (liquidlane.QuoteCandidate, error) {
	if seen[leg.CandidateID] {
		return liquidlane.QuoteCandidate{}, errors.Errorf("duplicate candidate %q", leg.CandidateID)
	}
	seen[leg.CandidateID] = true
	candidate, exists := candidates[leg.CandidateID]
	if !exists {
		return liquidlane.QuoteCandidate{}, errors.Errorf("unknown candidate %q", leg.CandidateID)
	}
	if candidate.Route.TokenOut != tokenOut {
		return liquidlane.QuoteCandidate{}, errors.Errorf("candidate %q asset %s does not match tokenOut %s",
			leg.CandidateID, candidate.Route.TokenOut.Hex(), tokenOut.Hex())
	}
	if leg.AmountIn == nil || leg.AmountIn.Sign() <= 0 {
		return liquidlane.QuoteCandidate{}, errors.Errorf("leg %d has invalid amountIn %v", index, leg.AmountIn)
	}
	if leg.AmountOut == nil || leg.AmountOut.Sign() <= 0 {
		return liquidlane.QuoteCandidate{}, errors.Errorf("leg %d has invalid amountOut %v", index, leg.AmountOut)
	}
	if candidate.MaxAmountOut == nil || candidate.MaxAmountOut.Sign() <= 0 ||
		leg.AmountOut.Cmp(candidate.MaxAmountOut) > 0 {
		return liquidlane.QuoteCandidate{}, errors.Errorf("leg %d amountOut %s exceeds candidate maxAmountOut %v",
			index, leg.AmountOut, candidate.MaxAmountOut)
	}
	if candidate.Rate == nil || candidate.Rate.Sign() <= 0 {
		return liquidlane.QuoteCandidate{}, errors.Errorf("candidate %q has invalid rate %v", leg.CandidateID, candidate.Rate)
	}
	if candidate.MinAmountIn != nil && leg.AmountIn.Cmp(candidate.MinAmountIn) < 0 {
		return liquidlane.QuoteCandidate{}, errors.Errorf("leg %d amountIn %s is below candidate minAmountIn %s",
			index, leg.AmountIn, candidate.MinAmountIn)
	}
	if (requireFullCoverage || candidate.DiscountID != nil) && (candidate.MaxAmountIn == nil || leg.AmountIn.Cmp(candidate.MaxAmountIn) > 0) {
		return liquidlane.QuoteCandidate{}, errors.Errorf("leg %d amountIn %s exceeds candidate maxAmountIn %v",
			index, leg.AmountIn, candidate.MaxAmountIn)
	}
	if achievable := candidate.AmountOutFor(leg.AmountIn); leg.AmountOut.Cmp(achievable) > 0 {
		return liquidlane.QuoteCandidate{}, errors.Errorf("leg %d output %s exceeds candidate payout %s", index, leg.AmountOut, achievable)
	}
	return candidate, nil
}
