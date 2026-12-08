// Package settlementroute defines the output of a validated atomic conversion.
package settlementroute

import (
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

const MaxSlippageBps = 500

// Terms selects a manual quote tolerance or the required payout for a fresh route.
// The two fields are mutually exclusive. When both are nil, the provider uses Auto.
type Terms struct {
	MaxSlippageBps *int64
	Minimum        *big.Int
}

type Quote struct {
	Router             common.Address
	Data               []byte
	Minimum            *big.Int
	Exchange           string
	ValidUntil         time.Time
	EstimatedAmountOut string
	SlippageTolerance  float64 // percent, so 0.05 is 5 basis points
}
