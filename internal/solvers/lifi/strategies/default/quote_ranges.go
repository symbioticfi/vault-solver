package defaultstrategy

import (
	"fmt"
	"math/big"
	"sort"
	"time"

	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	liquidstrategies "github.com/symbioticfi/vault-solver/internal/liquidlane/strategies"
	liquidgreedy "github.com/symbioticfi/vault-solver/internal/liquidlane/strategies/greedy"
	"github.com/symbioticfi/vault-solver/internal/solvers/lifi/strategies/types"
)

// errNoQuote marks a pair the strategy declines to quote; the wrapping error names the failed check.
var errNoQuote = errors.New("no quote")

func (s *Strategy) buildQuoteRanges(
	candidates []liquidlane.QuoteCandidate,
	maxRoutes int,
	pricing liquidstrategies.GasPricing,
) ([]types.QuoteRange, map[liquidlane.CandidateID]liquidlane.QuoteCandidate, error) {
	candidates = liquidgreedy.BestRouteCandidates(candidates, maxRoutes)
	if len(candidates) == 0 {
		return nil, nil, errors.Errorf("%w: no candidate survives best-route selection", errNoQuote)
	}
	maximum, routeCount, privateRouteCount := quoteBounds(candidates)
	if maximum.Sign() <= 0 {
		return nil, nil, errors.Errorf("%w: quote maximum %s across %d routes is not positive", errNoQuote, maximum, routeCount)
	}
	maxGasCost := pricing.MaxCost(routeCount, privateRouteCount)
	breakpoints := quoteBreakpoints(maximum, s.minAmount, s.rangeCount)
	if len(breakpoints) == 0 {
		return nil, nil, errors.Errorf("%w: quote maximum %s is below minimum amount %s", errNoQuote, maximum, s.minAmount)
	}
	ranges := make([]types.QuoteRange, 0, len(breakpoints))
	unsafe, lastUnpriced := 0, ""
	lower := new(big.Int).Set(s.minAmount)
	for _, upper := range breakpoints {
		if upper.Cmp(lower) < 0 {
			continue
		}
		safeLower := s.firstSafeRangeInput(candidates, lower, upper, maxGasCost, routeCount)
		if safeLower == nil {
			unsafe++
			lower = new(big.Int).Add(upper, big.NewInt(1))
			continue
		}
		quoteRange, unpriced, err := s.priceQuoteRange(
			candidates, maxRoutes, safeLower, upper, maxGasCost, routeCount, pricing,
		)
		if err != nil {
			return nil, nil, err
		}
		if quoteRange != nil {
			ranges = append(ranges, *quoteRange)
		} else {
			lastUnpriced = unpriced
		}
		lower = new(big.Int).Add(upper, big.NewInt(1))
	}
	if len(ranges) == 0 {
		reason := fmt.Sprintf(
			"no range priced up to maximum %s: %d of %d ranges have no input whose loss-adjusted floor rate pays positive output (max gas cost %s)",
			maximum, unsafe, len(breakpoints), maxGasCost)
		if lastUnpriced != "" {
			reason += "; last unpriced range: " + lastUnpriced
		}
		return nil, nil, errors.Errorf("%w: %s", errNoQuote, reason)
	}
	used := make(map[liquidlane.CandidateID]liquidlane.QuoteCandidate, len(candidates))
	for _, candidate := range candidates {
		used[candidate.ID] = candidate
	}
	return ranges, used, nil
}

func (s *Strategy) firstSafeRangeInput(
	candidates []liquidlane.QuoteCandidate,
	lower *big.Int,
	upper *big.Int,
	maxGasCost *big.Int,
	routeCount int,
) *big.Int {
	outputBufferBps := 2 * s.cfg.PriceBufferBps
	inDecimals := candidates[0].Route.TokenInDecimals
	outDecimals := candidates[0].Route.TokenOutDecimals
	isSafeInput := func(amount *big.Int) bool {
		rate := candidateFloorRate(
			candidates,
			amount,
			upper,
			maxGasCost,
			routeCount,
			outputBufferBps,
			inDecimals,
			outDecimals,
		)
		return rate.Sign() > 0 &&
			liquidlane.AmountOutForRate(amount, rate, inDecimals, outDecimals).Sign() > 0
	}
	if isSafeInput(lower) {
		return new(big.Int).Set(lower)
	}
	if !isSafeInput(upper) {
		return nil
	}

	// Raising the lower bound can exclude unusable inputs and reduces the
	// rounding and gas loss that the quoted rate needs to cover.
	unsafeInput := new(big.Int).Set(lower)
	safeInput := new(big.Int).Set(upper)
	one := big.NewInt(1)
	for new(big.Int).Sub(safeInput, unsafeInput).Cmp(one) > 0 {
		midpoint := new(big.Int).Add(unsafeInput, safeInput)
		midpoint.Rsh(midpoint, 1)
		if isSafeInput(midpoint) {
			safeInput.Set(midpoint)
		} else {
			unsafeInput.Set(midpoint)
		}
	}
	return safeInput
}

func (s *Strategy) priceQuoteRange(
	candidates []liquidlane.QuoteCandidate,
	maxRoutes int,
	lower *big.Int,
	upper *big.Int,
	maxGasCost *big.Int,
	routeCount int,
	pricing liquidstrategies.GasPricing,
) (quoteRange *types.QuoteRange, declineReason string, err error) {
	trace, lastDecline := liquidstrategies.DecisionTrace(nil).RecordDeclines()
	quoteAt := func(amount *big.Int) (*liquidstrategies.QuoteSolution, error) {
		return liquidgreedy.SolveQuote(liquidstrategies.QuoteTask{
			ExactInput:      amount,
			Candidates:      candidates,
			MaxRoutes:       maxRoutes,
			MinInput:        s.minAmount,
			OutputBufferBps: 2 * s.cfg.PriceBufferBps,
			InputPolicy:     liquidstrategies.RejectUncoveredInput,
			GasPricing:      &pricing,
			Trace:           trace,
		})
	}
	lowerQuote, err := quoteAt(lower)
	if err != nil {
		return nil, "", err
	}
	if lowerQuote == nil {
		return nil, fmt.Sprintf("no quote at lower bound %s: %s", lower, lastDecline()), nil
	}
	upperQuote, err := quoteAt(upper)
	if err != nil {
		return nil, "", err
	}
	if upperQuote == nil {
		return nil, fmt.Sprintf("no quote at upper bound %s: %s", upper, lastDecline()), nil
	}

	inDecimals := candidates[0].Route.TokenInDecimals
	outDecimals := candidates[0].Route.TokenOutDecimals
	rate := maximumNonOverquotingRate(lowerQuote.AmountOut, lower, inDecimals, outDecimals)
	upperRate := maximumNonOverquotingRate(upperQuote.AmountOut, upper, inDecimals, outDecimals)
	if upperRate.Cmp(rate) < 0 {
		rate = upperRate
	}
	floorRate := candidateFloorRate(
		candidates,
		lower,
		upper,
		maxGasCost,
		routeCount,
		2*s.cfg.PriceBufferBps,
		inDecimals,
		outDecimals,
	)
	if floorRate.Cmp(rate) < 0 {
		rate = floorRate
	}
	if rate.Sign() <= 0 {
		return nil, fmt.Sprintf("range [%s,%s] rate %s is not positive", lower, upper, rate), nil
	}
	if liquidlane.AmountOutForRate(lower, rate, inDecimals, outDecimals).Sign() <= 0 {
		return nil, fmt.Sprintf("range [%s,%s] rate %s pays zero output at its lower bound", lower, upper, rate), nil
	}
	return &types.QuoteRange{
		MinAmount: new(big.Int).Set(lower),
		MaxAmount: new(big.Int).Set(upper),
		Quote:     fixedPointDecimal(rate, rateScaleDigits),
	}, "", nil
}

// maximumNonOverquotingRate returns the largest fixed-point rate whose rounded
// output at amountIn does not exceed amountOut.
func maximumNonOverquotingRate(
	amountOut *big.Int,
	amountIn *big.Int,
	inDecimals int,
	outDecimals int,
) *big.Int {
	if amountOut == nil || amountOut.Sign() < 0 || amountIn == nil || amountIn.Sign() <= 0 {
		return new(big.Int)
	}
	// The first rate that rounds to amountOut+1 is the exclusive upper bound.
	// RateForAmountOut floors it, so step back only when the bound is exact.
	rate := liquidlane.RateForAmountOut(
		new(big.Int).Add(amountOut, big.NewInt(1)),
		amountIn,
		inDecimals,
		outDecimals,
	)
	if liquidlane.AmountOutForRate(amountIn, rate, inDecimals, outDecimals).Cmp(amountOut) > 0 {
		rate.Sub(rate, big.NewInt(1))
	}
	return rate
}

func quoteBounds(
	candidates []liquidlane.QuoteCandidate,
) (maximum *big.Int, routeCount int, privateRouteCount int) {
	type route struct {
		maxInput *big.Int
		private  bool
	}
	byRoute := make(map[liquidlane.RouteID]route)
	for _, candidate := range candidates {
		item := byRoute[candidate.Route.ID]
		if item.maxInput == nil || candidate.MaxAmountIn.Cmp(item.maxInput) > 0 {
			item.maxInput = candidate.MaxAmountIn
		}
		item.private = item.private || candidate.DiscountID != nil
		byRoute[candidate.Route.ID] = item
	}
	total := new(big.Int)
	private := 0
	for _, item := range byRoute {
		total.Add(total, item.maxInput)
		if item.private {
			private++
		}
	}
	return total, len(byRoute), private
}

func candidateFloorRate(
	candidates []liquidlane.QuoteCandidate,
	minimumInput *big.Int,
	maximumInput *big.Int,
	gasCost *big.Int,
	routeCount int,
	outputBufferBps int,
	inDecimals int,
	outDecimals int,
) *big.Int {
	if len(candidates) == 0 || routeCount <= 0 ||
		minimumInput == nil || minimumInput.Sign() <= 0 ||
		maximumInput == nil || maximumInput.Cmp(minimumInput) < 0 {
		return new(big.Int)
	}
	byRoute := make(map[liquidlane.RouteID][]liquidlane.QuoteCandidate)
	for _, candidate := range candidates {
		byRoute[candidate.Route.ID] = append(byRoute[candidate.Route.ID], candidate)
	}
	var rate *big.Int
	exactRoutes := 0
	for _, alternatives := range byRoute {
		maxInput := new(big.Int)
		var exact, bounded bool
		for _, candidate := range alternatives {
			if candidate.MaxAmountIn.Cmp(maxInput) > 0 {
				maxInput.Set(candidate.MaxAmountIn)
			}
			exact = exact || candidate.ExactPricing()
			bounded = bounded || candidate.MinAmountIn != nil
		}
		if exact {
			exactRoutes++
		}
		legLimit := minBig(maximumInput, maxInput)
		var best *big.Int
		if bounded {
			legMinimum := big.NewInt(1)
			if routeCount == 1 {
				legMinimum = minimumInput
			}
			best = coveredRangeFloor(alternatives, legMinimum, legLimit)
			if best == nil {
				return new(big.Int)
			}
		} else {
			for _, candidate := range alternatives {
				if candidate.MaxAmountIn.Cmp(legLimit) >= 0 && (best == nil || candidate.Rate.Cmp(best) > 0) {
					best = candidate.Rate
				}
			}
		}
		if best != nil && (rate == nil || best.Cmp(rate) < 0) {
			rate = liquidlane.CloneBig(best)
		}
	}
	if rate == nil || rate.Sign() <= 0 {
		return new(big.Int)
	}
	rate.Mul(rate, big.NewInt(int64(bpsDenominator-outputBufferBps)))
	rate.Div(rate, big.NewInt(bpsDenominator))

	// Every complete greedy plan uses at most routeCount candidates whose
	// effective rates are no lower than rate. Summing their floors loses at
	// most routeCount-1 output units; a non-zero output buffer can lose one more.
	// An exactly priced leg pays like the adapter, which floors getAmountOut
	// before its discount, so it can land one unit below a single floor at its
	// effective rate.
	loss := new(big.Int)
	if gasCost != nil {
		loss.Set(gasCost)
	}
	loss.Add(loss, big.NewInt(int64(routeCount-1+exactRoutes)))
	if outputBufferBps > 0 {
		loss.Add(loss, big.NewInt(1))
	}
	if loss.Sign() == 0 {
		return rate
	}
	lossRate := liquidlane.RateForAmountOut(loss, minimumInput, inDecimals, outDecimals)
	lossRate.Add(lossRate, big.NewInt(1))
	rate.Sub(rate, lossRate)
	if rate.Sign() <= 0 {
		return new(big.Int)
	}
	return rate
}

// coveredRangeFloor proves that every input in the interval has a tier. An
// interior tier can pay less than the tiers selected at the range's endpoints.
func coveredRangeFloor(alternatives []liquidlane.QuoteCandidate, lower, upper *big.Int) *big.Int {
	one := big.NewInt(1)
	start := func(candidate liquidlane.QuoteCandidate) *big.Int {
		if candidate.MinAmountIn != nil {
			return candidate.MinAmountIn
		}
		return one
	}
	sort.Slice(alternatives, func(i, j int) bool { return start(alternatives[i]).Cmp(start(alternatives[j])) < 0 })
	next := liquidlane.CloneBig(lower)
	var floor *big.Int
	for _, candidate := range alternatives {
		minimum := start(candidate)
		if minimum.Cmp(next) > 0 || minimum.Cmp(upper) > 0 {
			break
		}
		if candidate.MaxAmountIn.Cmp(lower) < 0 {
			continue
		}
		if candidate.MaxAmountIn.Cmp(next) >= 0 {
			next.Add(candidate.MaxAmountIn, one)
		}
		if floor == nil || candidate.Rate.Cmp(floor) < 0 {
			floor = candidate.Rate
		}
	}
	if next.Cmp(upper) <= 0 {
		return nil
	}
	return floor
}

func quoteBreakpoints(maximum, minimum *big.Int, targetCount int) []*big.Int {
	if maximum == nil || maximum.Cmp(minimum) < 0 || targetCount <= 0 {
		return nil
	}
	selected := map[string]*big.Int{maximum.String(): new(big.Int).Set(maximum)}
	for len(selected) < targetCount {
		points := sortedAmounts(selected)
		var bestMid, bestLow, bestHigh *big.Int
		low := new(big.Int).Set(minimum)
		for _, high := range points {
			mid := geometricMidpoint(low, high)
			if mid != nil && (bestMid == nil ||
				new(big.Int).Mul(high, bestLow).Cmp(new(big.Int).Mul(bestHigh, low)) > 0) {
				bestMid, bestLow, bestHigh = mid, new(big.Int).Set(low), new(big.Int).Set(high)
			}
			low = high
		}
		if bestMid == nil {
			break
		}
		selected[bestMid.String()] = bestMid
	}
	return sortedAmounts(selected)
}

func sortedAmounts(amounts map[string]*big.Int) []*big.Int {
	out := make([]*big.Int, 0, len(amounts))
	for _, amount := range amounts {
		out = append(out, amount)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Cmp(out[j]) < 0 })
	return out
}

func geometricMidpoint(lower, upper *big.Int) *big.Int {
	if lower.Sign() <= 0 || upper.Cmp(lower) <= 0 {
		return nil
	}
	mid := new(big.Int).Sqrt(new(big.Int).Mul(lower, upper))
	if mid.Cmp(lower) <= 0 {
		mid.Add(lower, big.NewInt(1))
	}
	if mid.Cmp(upper) >= 0 {
		return nil
	}
	return mid
}

func quoteExpiry(
	deadline time.Time,
	buffer time.Duration,
	used map[liquidlane.CandidateID]liquidlane.QuoteCandidate,
) int64 {
	expiry := deadline.Unix()
	for _, candidate := range used {
		if !candidate.ValidUntil.IsZero() {
			expiry = min(expiry, candidate.ValidUntil.Add(-buffer).Unix())
		}
	}
	return expiry
}
