package connector

import (
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
)

const discountTierPrefix = 0x4c4c5452 // LLTR

// ErrOutsideOracleRange is a normal miss when a different signed tier prices the leg.
var ErrOutsideOracleRange = errors.New("connector gross oracle value outside signed discount range")

func tierHeader(nonce *big.Int) uint64 {
	return new(big.Int).Rsh(nonce, 192).Uint64()
}

func validateDiscountRange(resolved *discounts.Resolved, nonce *big.Int, recipeHash common.Hash, gross *big.Int) error {
	bounds := resolved.OracleRange
	header := tierHeader(nonce)
	if header>>32 != discountTierPrefix {
		if bounds.Bounded() || resolved.RecipeHash != (common.Hash{}) {
			return errors.New("oracle range requires a tier-tagged signed discount")
		}
		return nil
	}
	count, index := uint16(header>>16), uint16(header)
	if count < 2 || index == 0 || index > count {
		return errors.Errorf("invalid signed discount tier %d of %d", index, count)
	}
	if resolved.RecipeHash == (common.Hash{}) || resolved.RecipeHash != recipeHash {
		return errors.Errorf("resolved recipe hash %s does not match active recipe %s", resolved.RecipeHash, recipeHash)
	}
	if (bounds.Min != nil) != (index > 1) || (bounds.Max != nil) != (index < count) {
		return errors.Errorf("signed discount tier %d of %d has unexpected gross bounds [%v, %v)", index, count, bounds.Min, bounds.Max)
	}
	if !bounds.Contains(gross) {
		return errors.Errorf("%w: value %s, bounds [%v, %v)", ErrOutsideOracleRange, gross, bounds.Min, bounds.Max)
	}
	return nil
}
