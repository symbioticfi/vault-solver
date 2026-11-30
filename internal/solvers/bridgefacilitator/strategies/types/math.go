package types

import (
	"math"
	"math/big"

	"github.com/go-errors/errors"
	threefrates "github.com/symbioticfi/vault-solver/internal/threef"
)

// PpmPerBps scales a basis-point rate to parts per million (1 bps = 100 ppm).
const PpmPerBps = 100.0

// yieldPpmScale is YIELD_PRECISION on-chain: yield is expectedReturn * 1e6 / principal (ppm).
const yieldPpmScale = 1_000_000

// YearSeconds is 3F's APR basis (365-day year, simple interest). An auction's maxRate is an APR and its
// expectedReturn covers rateBasisSeconds, so a per-term rate is just basis == YearSeconds.
const YearSeconds = threefrates.YearSeconds

// AuctionReturnBounds keeps native API rate precision in whole ppm before applying
// the same auction bounds as the Merkle solver.
func AuctionReturnBounds(principal *big.Int, maxRateBps float64, basisSeconds int64) (minimum, maximum *big.Int, err error) {
	ratePpm := math.Round(maxRateBps * PpmPerBps)
	if math.IsNaN(ratePpm) || math.IsInf(ratePpm, 0) || ratePpm <= 0 || ratePpm >= math.MaxInt64 {
		return nil, nil, errors.New("invalid 3F auction maxRate")
	}
	return threefrates.ReturnBounds(principal, big.NewRat(int64(ratePpm), 100), basisSeconds)
}

// ValidateYield checks the adapter's raw on-chain yield floor and both auction APR
// bounds, converted using rateBasisSeconds. It also validates webhook offers.
func ValidateYield(expectedReturn, principal, minYieldPpm *big.Int, maxRateBps float64, basisSeconds int64) error {
	// Reject a non-positive return: a 0 yield (what the pricing helpers produce when floor and maxRate are
	// both 0, or on dust principals) is never a real offer, so the pair is skipped rather than offered.
	if principal == nil || principal.Sign() <= 0 || expectedReturn == nil || expectedReturn.Sign() <= 0 {
		return errors.Errorf("invalid offer amounts (must be positive): principal=%v expectedReturn=%v", principal, expectedReturn)
	}
	if !MeetsMinYield(expectedReturn, principal, minYieldPpm) {
		return errors.Errorf("yield below minYieldPerRequest floor %s ppm", minYieldPpm)
	}
	minimum, maximum, err := AuctionReturnBounds(principal, maxRateBps, basisSeconds)
	if err != nil {
		return err
	}
	if expectedReturn.Cmp(minimum) < 0 {
		return errors.Errorf("yield below auction minimum at %g bps", maxRateBps/4)
	}
	if expectedReturn.Cmp(maximum) > 0 {
		return errors.Errorf("yield above auction maxRate %g bps", maxRateBps)
	}
	return nil
}

// ExpectedReturn is the return for principal at the annual rateBps over basisSeconds, truncated down:
// 3F's floor(amount * aprBps * rateBasisSeconds / (10_000 * 31_536_000)). maxRate has tenths-of-a-bps
// precision so rateBps*100 is whole ppm; the math is exact integer — a big.Float path drifts by 1 wei
// for principals above ~2^64.
func ExpectedReturn(principal *big.Int, rateBps float64, basisSeconds int64) *big.Int {
	_, maximum, err := AuctionReturnBounds(principal, rateBps, basisSeconds)
	if err != nil {
		return new(big.Int)
	}
	return maximum
}

// MinYieldReturn is the smallest expectedReturn on principal that clears the adapter's
// minYieldPerRequest floor: ceil(principal * minYieldPpm / 1e6). Pricing an offer here quotes the most
// competitive rate the adapter allows, rounded up so the realised yield is never a hair below the floor
// (which would revert the fill). Returns 0 when there is no floor (minYieldPpm <= 0).
func MinYieldReturn(principal, minYieldPpm *big.Int) *big.Int {
	return threefrates.MinYieldReturn(principal, minYieldPpm, yieldPpmScale)
}

// MeetsMinYield reports whether expectedReturn on principal clears the adapter's on-chain
// minYieldPerRequest floor (minYieldPpm, parts per million): expectedReturn/principal >= minYieldPpm/1e6.
// The on-chain fill enforces this exactly, so an offer under it settles as FAILED — the check is integer
// to avoid the float/bps rounding that lets a truncated maxRate offer land a hair below the floor.
func MeetsMinYield(expectedReturn, principal, minYieldPpm *big.Int) bool {
	return threefrates.MeetsMinYield(expectedReturn, principal, minYieldPpm, yieldPpmScale)
}

// PartialSafeMinYieldReturn is MinYieldReturn plus the margin that keeps partial consumptions clear of
// the floor; the math and its derivation are shared with the Merkle solver.
func PartialSafeMinYieldReturn(principal, minYieldPpm *big.Int) *big.Int {
	return threefrates.PartialSafeMinYieldReturn(principal, minYieldPpm, yieldPpmScale)
}

// OfferReturn is the shared 3F offer price inside the auction's [minimum, maximum] at the adapter's
// ppm floor.
func OfferReturn(principal, minYieldPpm, minimum, maximum *big.Int) *big.Int {
	return threefrates.OfferReturn(principal, minYieldPpm, yieldPpmScale, minimum, maximum)
}
