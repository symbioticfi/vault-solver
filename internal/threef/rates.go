// Package threef contains rate math shared by the native and Merkle 3F solvers.
package threef

import (
	"cmp"
	"math/big"
	"time"

	"github.com/go-errors/errors"
)

const YearSeconds int64 = 31_536_000

// MinYieldReturn is the smallest return that clears the policy's yield floor.
// The precision comes from the policy contract.
func MinYieldReturn(principal, minimumYield *big.Int, precision int64) *big.Int {
	if principal == nil || principal.Sign() <= 0 || minimumYield == nil || minimumYield.Sign() <= 0 || precision <= 0 {
		return new(big.Int)
	}
	return ceilQuotient(new(big.Int).Mul(principal, minimumYield), big.NewInt(precision))
}

// ReturnBounds converts the auction APR to its expectedReturn interval. The API
// requires at least a quarter of the lowest ramp APR, but exposes only the current
// maximum. A quarter of that maximum is a conservative floor, possibly higher than
// the actual minimum. Round the floor up and ceiling down to stay inside both bounds.
// An omitted (zero) basis retains the API's unscaled, per-term representation.
func ReturnBounds(principal *big.Int, maxAPR *big.Rat, basisSeconds int64) (minimum, maximum *big.Int, err error) {
	if principal == nil || principal.Sign() <= 0 || maxAPR == nil || maxAPR.Sign() <= 0 || basisSeconds < 0 {
		return nil, nil, errors.New("invalid 3F principal, auction maxRate or rateBasisSeconds")
	}
	if basisSeconds == 0 {
		basisSeconds = YearSeconds
	}
	numerator := new(big.Int).Mul(principal, maxAPR.Num())
	numerator.Mul(numerator, big.NewInt(basisSeconds))
	denominator := new(big.Int).Mul(maxAPR.Denom(), big.NewInt(10_000*YearSeconds))
	maximum = new(big.Int).Quo(numerator, denominator)
	denominator.Mul(denominator, big.NewInt(4))
	return ceilQuotient(numerator, denominator), maximum, nil
}

func ceilQuotient(numerator, denominator *big.Int) *big.Int {
	quotient, remainder := new(big.Int), new(big.Int)
	quotient.QuoRem(numerator, denominator, remainder)
	if remainder.Sign() != 0 {
		quotient.Add(quotient, big.NewInt(1))
	}
	return quotient
}

// partialMarginQuantum sizes the partial-consumption margin: one part per million of principal.
const partialMarginQuantum = 1_000_000

// MeetsMinYield reports whether expectedReturn on principal clears the policy's yield floor:
// expectedReturn/principal >= minimumYield/precision. The on-chain check is this exact integer comparison.
func MeetsMinYield(expectedReturn, principal, minimumYield *big.Int, precision int64) bool {
	if minimumYield == nil || minimumYield.Sign() <= 0 {
		return true
	}
	lhs := new(big.Int).Mul(expectedReturn, big.NewInt(precision))
	return lhs.Cmp(new(big.Int).Mul(principal, minimumYield)) >= 0
}

// PartialSafeMinYieldReturn prices an offer above MinYieldReturn by a margin that keeps PARTIAL
// consumptions clear of the floor. 3F pro-rates a partially consumed offer's return with floor
// division, yt = expectedReturn*pt/principal, while the floor requires ceil(pt*minimumYield/precision),
// so an offer priced exactly at MinYieldReturn carries under one base unit of slack and most partial
// amounts truncate one unit below the floor. (Mainnet tx 0xc637…8386: 30,000.035000 USDC offered at
// the 190 ppm floor was consumed at 29,946.365238 and delivered 5,689,809 against the required
// 5,689,810.)
//
// The margin is max(2, ceil(principal/1e6)): one ppm of principal, floored at two base units. Since
// margin*pt >= principal implies the pro-rated return exceeds the requirement by at least a full unit,
// this guarantees floor(return*pt/principal) >= ceil(pt*minimumYield/precision) for every pt >=
// principal/margin, for any floor, precision and token scale. Returns 0 when there is no floor, like
// MinYieldReturn.
func PartialSafeMinYieldReturn(principal, minimumYield *big.Int, precision int64) *big.Int {
	ret := MinYieldReturn(principal, minimumYield, precision)
	if ret.Sign() <= 0 {
		return ret
	}
	margin := ceilQuotient(principal, big.NewInt(partialMarginQuantum))
	if two := big.NewInt(2); margin.Cmp(two) < 0 {
		margin = two
	}
	return ret.Add(ret, margin)
}

// OfferReturn is the return both 3F solvers offer on principal inside the auction's [minimum, maximum]
// from ReturnBounds: the floor plus the partial-consumption margin, the auction maximum when there is
// no floor or when the margin overshoots a maximum that still clears the floor, and never below the
// auction minimum. The caller validates the result against its own bounds.
func OfferReturn(principal, minimumYield *big.Int, precision int64, minimum, maximum *big.Int) *big.Int {
	expected := PartialSafeMinYieldReturn(principal, minimumYield, precision)
	switch {
	case expected.Sign() <= 0:
		expected = new(big.Int).Set(maximum)
	case expected.Cmp(maximum) > 0 && MeetsMinYield(maximum, principal, minimumYield, precision):
		expected = new(big.Int).Set(maximum)
	}
	if expected.Cmp(minimum) < 0 {
		expected = new(big.Int).Set(minimum)
	}
	return expected
}

// OfferExpiration anchors an offer's expiration to the auction's solve start plus buffer, so the offer
// stays valid through the solve window whenever it is posted. A missing, malformed or past solve start
// uses now plus buffer.
func OfferExpiration(solveStart string, buffer time.Duration, now time.Time) time.Time {
	if start, err := time.Parse(time.RFC3339, solveStart); err == nil && start.After(now) {
		return start.Add(buffer)
	}
	return now.Add(buffer)
}

// SolveStart parses an auction's solve start. The zero time means it is missing or malformed.
func SolveStart(text string) time.Time {
	start, _ := time.Parse(time.RFC3339, text)
	return start
}

// SolveStartMalformed reports a solve start that is set but is not an RFC 3339 time. Such an auction
// is ignored: nothing can tell when it solves, so it is not bid on and an offer on it is left as listed.
func SolveStartMalformed(text string) bool {
	_, err := time.Parse(time.RFC3339, text)
	return text != "" && err != nil
}

// Locked reports whether an open offer on an auction solving at start is left as it is: the auction
// solves within lock from now, or is already solving. One with no solve start is never locked.
func Locked(start, now time.Time, lock time.Duration) bool {
	return !start.IsZero() && !start.After(now.Add(lock))
}

// CompareSolve orders two auctions by solve start for sizing: those still ahead of now, earliest
// first, then those with no solve start (the zero time), then those already solving, which get
// only what the others leave.
func CompareSolve(a, b, now time.Time) int {
	rank := func(start time.Time) int {
		switch {
		case start.After(now):
			return 0
		case start.IsZero():
			return 1
		}
		return 2
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), a.Compare(b))
}
