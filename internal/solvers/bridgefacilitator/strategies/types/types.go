// Package types defines the 3F-local strategy contract.
package types

import (
	"context"
	"fmt"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

type Strategy interface {
	DecideOffers(ctx context.Context, input OfferInput) (OfferOutput, error)
}

// OfferInput is the 3F strategy decision snapshot. It is intentionally solver-local. The solver only
// supplies raw facts — adapter liquidity/caps, open auctions, and the live offers it already holds; the
// strategy owns every decision (sizing, selection, dedup) built from them.
type OfferInput struct {
	Now        time.Time
	Adapters   []AdapterSnapshot
	Auctions   []AuctionSnapshot
	LiveOffers []LiveOffer
}

type AdapterSnapshot struct {
	ID string

	Adapter    common.Address
	Vault      common.Address
	Collateral common.Address

	Fundable      *big.Int
	OpenCount     int
	MaxAssets     *big.Int
	MinAssets     *big.Int
	MinYieldPpm   *big.Int // minYieldPerRequest in ppm — the exact on-chain floor (webhook derives bps if needed)
	MaxConcurrent int
}

type AuctionSnapshot struct {
	ID            string
	AuctionID     int64
	OriginalIndex int

	Request      common.Address
	Status       string
	DepositAsset common.Address

	AmountRequested *big.Int
	// RemainingAmount is AmountRequested minus this solver's live offers on the auction. It informs
	// remote strategies; the default strategy sizes every adapter against AmountRequested.
	RemainingAmount *big.Int
	// MaxRateBps is an APR when RateBasisSeconds is set, and the offer's expectedReturn covers
	// RateBasisSeconds of it (see types.ExpectedReturn); with RateBasisSeconds 0 it is a per-term rate.
	MaxRateBps float64
	// RateBasisSeconds is 3F's rateBasisSeconds: a year for auctions created after the APR switch, the
	// settlement delay for ones created before it, 0 when the API response predates the switch.
	RateBasisSeconds int64
	// SolveStart is when 3F starts solving the auction, the zero time when the API gives none.
	SolveStart time.Time
}

// LiveOffer is one offer the solver already holds through an adapter on an auction. The strategy uses
// these to reserve principal and request slots across discovery passes, and to decide whether to
// re-post an open pair's offer with new terms (the solver re-signs it with the live offer's nonce).
type LiveOffer struct {
	AdapterID      string
	AuctionID      int64
	Principal      *big.Int
	ExpectedReturn *big.Int // nil when the listing omitted it
	// Open means 3F has not accepted the offer yet (status SUBMITTED): a re-post replaces it. An
	// accepted or funded offer is final and only reserves capacity.
	Open bool
}

type OfferOutput struct {
	Offers []OfferExecution
	// Cancels withdraws open offers that can hold nothing any more. Their principal stays committed
	// for the pass: it is free only once the next listing shows them cancelled.
	Cancels []OfferCancel
	// Skips names, for each auction or adapter/auction pair passed over, the check that failed.
	Skips []OfferSkip
}

// OfferSkip is one decline: AdapterID is empty when the auction itself was skipped.
type OfferSkip struct {
	AuctionID int64
	AdapterID string
	Reason    string
}

func (s OfferSkip) String() string {
	if s.AdapterID == "" {
		return fmt.Sprintf("auction %d: %s", s.AuctionID, s.Reason)
	}
	return fmt.Sprintf("auction %d adapter %s: %s", s.AuctionID, s.AdapterID, s.Reason)
}

// OfferCancel withdraws Maker's open offer on an auction.
type OfferCancel struct {
	AuctionID int64
	Maker     common.Address
	Reason    string
}

// OfferExecution is the trusted strategy's execution output. The solver only signs and submits it.
type OfferExecution struct {
	AuctionID      int64
	Request        common.Address
	Maker          common.Address
	Principal      *big.Int
	ExpectedReturn *big.Int
	Reason         string
}
