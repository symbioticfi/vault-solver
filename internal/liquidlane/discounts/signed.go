package discounts

import (
	"context"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
)

// Selection identifies the route and economic floor chosen before resolving a fresh discount.
type Selection struct {
	DiscountID common.Hash
	Adapter    common.Address
	TokenIn    common.Address
	TokenOut   common.Address
	AmountIn   *big.Int

	MinAmountOut *big.Int
	// MaxAmountOut optionally bounds the uncapped payout by the selected capacity reservation.
	MaxAmountOut *big.Int
}

// Provider is the shared signed-discount API surface used by direct LiquidLane clients.
type Provider interface {
	ListDiscounts(ctx context.Context) (*List, error)
	Resolve(ctx context.Context, discountID, recipeExecutor string) (*Resolved, error)
}

// ValidateSigned verifies fresh signed terms against the selected route and current on-chain quote.
// It returns the currently executable output after the signed discount.
func ValidateSigned(
	signed *Signed,
	selection Selection,
	base liquidlane.FillQuote,
	validAfter time.Time,
) (*big.Int, error) {
	if err := ValidateSelection(signed, selection, validAfter); err != nil {
		return nil, err
	}
	if base.GrossAmountOut == nil || base.GrossAmountOut.Sign() <= 0 ||
		base.MinDiscount == nil || base.MinDiscount.Sign() < 0 {
		return nil, errors.Errorf("resolved discount has no current on-chain quote: grossAmountOut=%v minDiscountPpm=%v",
			base.GrossAmountOut, base.MinDiscount)
	}
	if signed.Terms.Discount == nil {
		return nil, errors.New("resolved discount is missing discount terms")
	}
	if signed.Terms.Discount.Cmp(base.MinDiscount) < 0 {
		return nil, errors.Errorf("resolved discount is below the adapter minimum: discountPpm=%s minDiscountPpm=%s",
			signed.Terms.Discount, base.MinDiscount)
	}
	amountOut := liquidlane.AmountOutAfterDiscount(base.GrossAmountOut, signed.Terms.Discount)
	if selection.MinAmountOut != nil && amountOut.Cmp(selection.MinAmountOut) < 0 {
		return nil, errors.Errorf("resolved discount no longer meets the selected minimum output: amountOut=%s minAmountOut=%s reservedAmountOut=%s grossAmountOut=%s discountPpm=%s",
			amountOut, selection.MinAmountOut, selection.MaxAmountOut, base.GrossAmountOut, signed.Terms.Discount)
	}
	if selection.MaxAmountOut != nil && amountOut.Cmp(selection.MaxAmountOut) > 0 {
		return nil, errors.Errorf("resolved discount exceeds the selected capacity reservation: amountOut=%s minAmountOut=%s reservedAmountOut=%s grossAmountOut=%s discountPpm=%s",
			amountOut, selection.MinAmountOut, selection.MaxAmountOut, base.GrossAmountOut, signed.Terms.Discount)
	}
	return amountOut, nil
}

// ValidateSelection verifies signed identity, route binding, and execution deadlines.
func ValidateSelection(signed *Signed, selection Selection, validAfter time.Time) error {
	if signed == nil {
		return errors.New("resolved discount is nil")
	}
	if signed.DiscountID != selection.DiscountID {
		return errors.Errorf("resolved discount id %s does not match selected %s", signed.DiscountID.Hex(), selection.DiscountID.Hex())
	}
	if signed.Adapter != selection.Adapter || signed.Terms.TokenToRedeem != selection.TokenIn {
		return errors.Errorf("resolved discount route %s/%s does not match selected route %s/%s",
			signed.Adapter.Hex(), signed.Terms.TokenToRedeem.Hex(), selection.Adapter.Hex(), selection.TokenIn.Hex())
	}
	if signed.Terms.Deadline == nil || signed.ProtocolDeadline == nil {
		return errors.New("resolved discount is missing deadlines")
	}
	cutoff := big.NewInt(validAfter.Unix())
	if signed.Terms.Deadline.Cmp(cutoff) <= 0 || signed.ProtocolDeadline.Cmp(cutoff) <= 0 {
		return errors.Errorf("resolved discount expires before the execution safety window: deadline=%s protocolDeadline=%s validAfter=%s",
			signed.Terms.Deadline, signed.ProtocolDeadline, cutoff)
	}
	return nil
}

// ResolveAndValidate fetches fresh signed terms and binds them to a selected route and current quote.
func ResolveAndValidate(
	ctx context.Context,
	provider Provider,
	selection Selection,
	base liquidlane.FillQuote,
	validAfter time.Time,
) (*Signed, error) {
	if provider == nil {
		return nil, errors.New("discount route cannot be resolved")
	}
	resolved, err := provider.Resolve(ctx, selection.DiscountID.Hex(), "")
	if err != nil {
		return nil, err
	}
	return ParseAndValidate(resolved, selection, base, validAfter)
}

// ParseAndValidate parses a resolved backend payload and validates it against current route facts.
func ParseAndValidate(
	resolved *Resolved,
	selection Selection,
	base liquidlane.FillQuote,
	validAfter time.Time,
) (*Signed, error) {
	signed, err := ParseSigned(resolved)
	if err != nil {
		return nil, err
	}
	if _, err := ValidateSigned(signed, selection, base, validAfter); err != nil {
		return nil, err
	}
	return signed, nil
}

// ResolveSelected fetches and validates the signed discount chosen for one exact fill route.
func ResolveSelected(
	ctx context.Context,
	provider Provider,
	selection Selection,
	physical []liquidlane.FillQuote,
	validAfter time.Time,
) (*Signed, error) {
	base, ok := FindFillQuote(
		physical,
		selection.Adapter,
		selection.TokenIn,
		selection.TokenOut,
		selection.AmountIn,
	)
	if !ok {
		return nil, errors.Errorf("resolved discount has no current on-chain quote for adapter %s tokenIn %s tokenOut %s amountIn %v",
			selection.Adapter.Hex(), selection.TokenIn.Hex(), selection.TokenOut.Hex(), selection.AmountIn)
	}
	return ResolveAndValidate(ctx, provider, selection, base, validAfter)
}

// RefreshFillQuotes rebinds resolved discount candidates to a newer physical adapter snapshot.
func RefreshFillQuotes(
	candidates []liquidlane.FillQuote,
	resolved map[common.Hash]*Signed,
	physical []liquidlane.FillQuote,
	now time.Time,
) ([]liquidlane.FillQuote, []OfferIssue) {
	baseByRoute := make(map[liquidlane.RouteID]liquidlane.FillQuote, len(physical))
	for _, base := range physical {
		baseByRoute[base.ID] = base
	}
	quotes := make([]liquidlane.FillQuote, 0, len(candidates))
	issues := make([]OfferIssue, 0)
	for _, candidate := range candidates {
		if candidate.DiscountID == nil {
			continue
		}
		signed := resolved[*candidate.DiscountID]
		base, ok := baseByRoute[candidate.ID]
		if signed == nil || !ok {
			continue
		}
		// ValidateSigned bounds the signed discount by the refreshed adapter minimum.
		candidate.MaxAssets = minPositive(candidate.MaxAssets, base.MaxAssets)
		if candidate.MaxAssets.Sign() <= 0 {
			continue
		}
		maxAmountOut, err := ValidateSigned(signed, Selection{
			DiscountID: *candidate.DiscountID,
			Adapter:    candidate.Adapter,
			TokenIn:    candidate.TokenIn,
		}, base, now)
		if err != nil {
			issues = append(issues, OfferIssue{DiscountID: candidate.DiscountID.Hex(), Err: err})
			continue
		}
		candidate.AmountIn = liquidlane.CloneBig(base.AmountIn)
		candidate.GrossAmountOut = liquidlane.CloneBig(base.GrossAmountOut)
		candidate.MaxAmountOut = maxAmountOut
		candidate.MaxRate = liquidlane.RateForAmountOut(
			maxAmountOut, base.AmountIn, base.TokenInDecimals, base.TokenOutDecimals,
		)
		candidate.Discount = liquidlane.CloneBig(signed.Terms.Discount)
		candidate.MinDiscount = liquidlane.CloneBig(base.MinDiscount)
		candidate.ValidUntil = ValidUntil(signed)
		quotes = append(quotes, candidate)
	}
	return quotes, issues
}

// FindFillQuote returns the current physical quote matching a selected route and exact amount.
func FindFillQuote(
	quotes []liquidlane.FillQuote,
	adapter, tokenIn, tokenOut common.Address,
	amountIn *big.Int,
) (liquidlane.FillQuote, bool) {
	for _, quote := range quotes {
		if quote.Adapter == adapter && quote.TokenIn == tokenIn && quote.TokenOut == tokenOut &&
			amountIn != nil && quote.AmountIn != nil && quote.AmountIn.Cmp(amountIn) == 0 {
			return quote, true
		}
	}
	return liquidlane.FillQuote{}, false
}

// ValidUntil returns the earliest signed discount deadline.
func ValidUntil(signed *Signed) time.Time {
	if signed == nil || signed.Terms.Deadline == nil || signed.ProtocolDeadline == nil {
		return time.Time{}
	}
	deadline := signed.Terms.Deadline
	if signed.ProtocolDeadline.Cmp(deadline) < 0 {
		deadline = signed.ProtocolDeadline
	}
	return time.Unix(deadline.Int64(), 0)
}
