package threef

import (
	"math/big"
	"slices"
	"testing"
	"time"
)

func TestMinYieldReturnAtPolicyPrecision(t *testing.T) {
	for _, tc := range []struct {
		name             string
		principal, floor int64
		precision, want  int64
	}{
		{"native ppm", 10_000_001, 190, 1_000_000, 1901},
		{"merkle 1e8", 10_000_001, 19_000, 100_000_000, 1901},
		{"exact amount", 10_000_000, 19_000, 100_000_000, 1900},
		{"zero floor", 10_000_001, 0, 100_000_000, 0},
		{"invalid precision", 10_000_001, 19_000, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MinYieldReturn(big.NewInt(tc.principal), big.NewInt(tc.floor), tc.precision); got.Int64() != tc.want {
				t.Fatalf("minimum yield = %s, want %d", got, tc.want)
			}
		})
	}
}

func TestReturnBounds(t *testing.T) {
	for _, tc := range []struct {
		name             string
		principal, rate  string
		basis            int64
		minimum, maximum string
	}{
		{"annual", "100000000", "100", YearSeconds, "250000", "1000000"},
		{"daily", "365000000", "100", 86400, "2500", "10000"},
		{"omitted basis", "100000000", "100", 0, "250000", "1000000"},
		{"rounding", "100001", "100", YearSeconds, "251", "1000"},
		{"decimal APR", "100000000000000000000001", "1.9", YearSeconds, "4750000000000000001", "19000000000000000000"},
		{"dust cannot fit", "1", "100", YearSeconds, "1", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			principal, _ := new(big.Int).SetString(tc.principal, 10)
			rate, _ := new(big.Rat).SetString(tc.rate)
			originalRate := new(big.Rat).Set(rate)
			minimum, maximum, err := ReturnBounds(principal, rate, tc.basis)
			if err != nil || minimum.String() != tc.minimum || maximum.String() != tc.maximum {
				t.Fatalf("bounds = %v, %v, %v; want %s, %s", minimum, maximum, err, tc.minimum, tc.maximum)
			}
			if principal.String() != tc.principal || rate.Cmp(originalRate) != 0 {
				t.Fatal("mutated input")
			}
		})
	}
}

func TestReturnBoundsRejectsInvalidInput(t *testing.T) {
	for _, tc := range []struct {
		name      string
		principal *big.Int
		rate      *big.Rat
		basis     int64
	}{
		{"missing principal", nil, big.NewRat(100, 1), YearSeconds},
		{"zero principal", new(big.Int), big.NewRat(100, 1), YearSeconds},
		{"missing rate", big.NewInt(100), nil, YearSeconds},
		{"zero rate", big.NewInt(100), new(big.Rat), YearSeconds},
		{"negative rate", big.NewInt(100), big.NewRat(-100, 1), YearSeconds},
		{"negative basis", big.NewInt(100), big.NewRat(100, 1), -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ReturnBounds(tc.principal, tc.rate, tc.basis); err == nil {
				t.Fatal("invalid inputs accepted")
			}
		})
	}
}

func TestOfferReturn(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		principal, floor          int64
		precision                 int64
		minimum, maximum, wantRet int64
	}{
		{"floor plus margin, ppm", 100_000_000, 80_000, 1_000_000, 2_500_000, 10_000_000, 8_000_100},
		{"floor plus margin, 1e8", 100_000_000, 8_000_000, 100_000_000, 2_500_000, 10_000_000, 8_000_100},
		{"dust margin is two units", 800_001, 19_000, 100_000_000, 40, 160, 155},
		{"no floor uses the maximum", 100_000_000, 0, 100_000_000, 250_000, 1_000_000, 1_000_000},
		{"margin overshoots a maximum that clears the floor", 100_000_000, 8_000_000, 100_000_000, 2_000_001, 8_000_005, 8_000_005},
		{"maximum below the floor keeps the floor price", 100_000_000, 8_000_000, 100_000_000, 1_750_000, 7_000_000, 8_000_100},
		{"raised to the auction minimum", 100_000_000, 10_000, 100_000_000, 250_000, 1_000_000, 250_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := OfferReturn(big.NewInt(tc.principal), big.NewInt(tc.floor), tc.precision, big.NewInt(tc.minimum), big.NewInt(tc.maximum))
			if got.Int64() != tc.wantRet {
				t.Fatalf("offer return = %s, want %d", got, tc.wantRet)
			}
		})
	}
}

// The mainnet partial consumption that failed at the exact floor, at both policy precisions: 3F
// pro-rates the return with floor division and the policy requires the rounded-up floor on the part.
func TestPartialSafeMinYieldReturnClearsPartialConsumption(t *testing.T) {
	principal, part := big.NewInt(30_000_035_000), big.NewInt(29_946_365_238)
	for _, tc := range []struct {
		name             string
		floor, precision int64
	}{
		{"native ppm", 190, 1_000_000},
		{"merkle 1e8", 19_000, 100_000_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			floor := big.NewInt(tc.floor)
			prorated := func(offered *big.Int) *big.Int {
				return new(big.Int).Quo(new(big.Int).Mul(offered, part), principal)
			}
			if exact := MinYieldReturn(principal, floor, tc.precision); MeetsMinYield(prorated(exact), part, floor, tc.precision) {
				t.Fatalf("exact floor %s unexpectedly survives the partial consumption", exact)
			}
			if safe := PartialSafeMinYieldReturn(principal, floor, tc.precision); !MeetsMinYield(prorated(safe), part, floor, tc.precision) {
				t.Fatalf("margin price %s fails the partial consumption", safe)
			}
		})
	}
}

func TestOfferExpiration(t *testing.T) {
	now := time.Unix(1_900_000_000, 0)
	for _, tc := range []struct {
		name, solveStart string
		want             int64
	}{
		{"future solve start", "2030-03-17T18:00:00Z", 1_900_000_800 + 7200},
		{"past solve start", "2020-01-01T00:00:00Z", 1_900_000_000 + 7200},
		{"missing solve start", "", 1_900_000_000 + 7200},
		{"malformed solve start", "soon", 1_900_000_000 + 7200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OfferExpiration(tc.solveStart, 2*time.Hour, now).Unix(); got != tc.want {
				t.Fatalf("expiration = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestLocked(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return now.Add(time.Duration(minutes) * time.Minute) }
	for _, tc := range []struct {
		name  string
		start time.Time
		want  bool
	}{
		{"solves after the lock", at(6), false},
		{"solves at the lock", at(5), true},
		{"solves inside the lock", at(1), true},
		{"already solving", at(-30), true},
		{"no solve start", time.Time{}, false},
	} {
		if got := Locked(tc.start, now, 5*time.Minute); got != tc.want {
			t.Errorf("%s: Locked = %t, want %t", tc.name, got, tc.want)
		}
	}
	if got := SolveStart("2026-02-16T12:00:00.000Z"); got.Unix() != 1771243200 {
		t.Errorf("SolveStart = %v", got)
	}
	if !SolveStart("").IsZero() || !SolveStart("soon").IsZero() {
		t.Error("a missing or malformed solve start must be the zero time")
	}
	if SolveStartMalformed("") || SolveStartMalformed("2026-02-16T12:00:00.000Z") || !SolveStartMalformed("soon") {
		t.Error("only a solve start that is set and unreadable is malformed")
	}
}

func TestCompareSolve(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return now.Add(time.Duration(minutes) * time.Minute) }
	starts := []time.Time{{}, at(240), at(-5), at(30), {}, at(-60), at(31)}
	slices.SortStableFunc(starts, func(a, b time.Time) int { return CompareSolve(a, b, now) })
	want := []time.Time{at(30), at(31), at(240), {}, {}, at(-60), at(-5)}
	if !slices.Equal(starts, want) {
		t.Errorf("order = %v, want %v", starts, want)
	}
	if CompareSolve(at(30), at(30), now) != 0 {
		t.Error("equal solve starts must compare equal")
	}
}
