package liquidlane

import (
	"math/big"
	"testing"
)

func TestParseOracleRange(t *testing.T) {
	for _, tc := range []struct {
		name          string
		min, max      *string
		valid, inside bool
		probe         int64
	}{
		{name: "omitted", valid: true, probe: 20, inside: true},
		{name: "inclusive lower", min: new("20"), max: new("40"), valid: true, probe: 20, inside: true},
		{name: "exclusive upper", min: new("20"), max: new("40"), valid: true, probe: 40},
		{name: "open upper", min: new("20"), valid: true, probe: 40, inside: true},
		{name: "open lower", max: new("40"), valid: true, probe: 20, inside: true},
		{name: "explicit empty", min: new("")},
		{name: "plus sign", min: new("+20")},
		{name: "zero", min: new("0")},
		{name: "equal bounds", min: new("20"), max: new("20")},
		{name: "inverted bounds", min: new("21"), max: new("20")},
		{name: "over uint128", min: new("340282366920938463463374607431768211456")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bounds, err := ParseOracleRange(tc.min, tc.max)
			if (err == nil) != tc.valid {
				t.Fatalf("ParseOracleRange returned %+v and %v, valid want %t", bounds, err, tc.valid)
			}
			if tc.valid && bounds.Contains(big.NewInt(tc.probe)) != tc.inside {
				t.Fatalf("range %+v contains %d incorrectly", bounds, tc.probe)
			}
		})
	}
}
