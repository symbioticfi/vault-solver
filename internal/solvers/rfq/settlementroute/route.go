// Package settlementroute defines the output of a validated atomic conversion.
package settlementroute

import (
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
)

const MaxSlippageBps = 500

type Quote struct {
	Router             common.Address
	Data               []byte
	Minimum            *big.Int
	Slippage           string
	Exchange           string
	ValidUntil         time.Time
	EstimatedAmountOut string
}

// ValidateMaxSlippageBps checks the optional RFQ preference. An absent value selects Auto.
func ValidateMaxSlippageBps(maxSlippage *int64) error {
	if maxSlippage != nil && (*maxSlippage < 1 || *maxSlippage > MaxSlippageBps) {
		return errors.Errorf("maxSlippageBps %d must be between 1 and %d", *maxSlippage, MaxSlippageBps)
	}
	return nil
}
