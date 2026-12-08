// Package settlementroute defines the output of a validated atomic conversion.
package settlementroute

import (
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

const MaxSlippageBps = 500

type Quote struct {
	Router             common.Address
	Data               []byte
	Minimum            *big.Int
	Exchange           string
	ValidUntil         time.Time
	EstimatedAmountOut string
}
