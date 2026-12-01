package liquidlane

import (
	"math/big"
	"strings"

	"github.com/go-errors/errors"
)

// OracleRange limits the undiscounted oracle value in payout token base units.
// Min is inclusive and Max is exclusive. Nil bounds are open.
type OracleRange struct {
	Min, Max *big.Int
}

func ParseOracleRange(minimum, maximum *string) (OracleRange, error) {
	minValue, err := parseOracleCutoff(minimum, "minOracleValue")
	if err != nil {
		return OracleRange{}, err
	}
	maxValue, err := parseOracleCutoff(maximum, "maxOracleValue")
	if err != nil {
		return OracleRange{}, err
	}
	if minValue != nil && maxValue != nil && minValue.Cmp(maxValue) >= 0 {
		return OracleRange{}, errors.Errorf("minOracleValue %s must be below maxOracleValue %s", minValue, maxValue)
	}
	return OracleRange{Min: minValue, Max: maxValue}, nil
}

func parseOracleCutoff(text *string, field string) (*big.Int, error) {
	if text == nil {
		return nil, nil
	}
	value, ok := new(big.Int).SetString(*text, 10)
	if !ok || value.Sign() <= 0 || value.BitLen() > 128 || strings.HasPrefix(*text, "+") {
		return nil, errors.Errorf("%s must be a positive uint128 decimal, got %q", field, *text)
	}
	return value, nil
}

func (r OracleRange) Bounded() bool { return r.Min != nil || r.Max != nil }

func (r OracleRange) Contains(value *big.Int) bool {
	return (r.Min == nil || value.Cmp(r.Min) >= 0) && (r.Max == nil || value.Cmp(r.Max) < 0)
}
