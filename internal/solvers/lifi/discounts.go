package lifi

import (
	"context"
	"sort"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"golang.org/x/sync/errgroup"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
	"github.com/symbioticfi/vault-solver/internal/observability"
)

const (
	maxPrivateDiscountsPerFill = 16
	maxConcurrentResolutions   = 4
)

func (s *Solver) quoteDiscountInventories(
	ctx context.Context,
	bases []liquidlane.Inventory,
	now time.Time,
) ([]liquidlane.Inventory, bool, error) {
	if s.discounts == nil {
		return nil, false, nil
	}
	listed, err := s.discounts.ListDiscounts(ctx)
	if err != nil {
		s.retries.discountLists.Fail(ctx, err, "private discounts: list for quote")
		return nil, true, err
	}
	s.retries.discountLists.Ok(ctx)
	inventory, issues := discounts.MatchInventories(listed, bases, discounts.MatchOptions{Now: now})
	s.logDiscountIssues(ctx, issues)
	return inventory, len(issues) > 0, nil
}

func (s *Solver) fillDiscountQuotes(
	ctx context.Context,
	bases []liquidlane.FillQuote,
	now time.Time,
) ([]liquidlane.FillQuote, map[common.Hash]*discounts.Signed) {
	if s.discounts == nil || len(bases) == 0 {
		return nil, nil
	}
	baseByRoute := make(map[liquidlane.RouteID]liquidlane.FillQuote, len(bases))
	for _, quote := range bases {
		baseByRoute[quote.ID] = quote
	}
	listed, err := s.discounts.ListDiscounts(ctx)
	if err != nil {
		observability.ErrorUnlessCanceled(ctx, err, "private discounts: list for fill")
		return nil, nil
	}
	// Rank advertised discounts by their exact payout rate at the order amount before resolving.
	candidates, issues := discounts.AdvertisedFillQuotes(listed, bases, discounts.MatchOptions{Now: now})
	s.logDiscountIssues(ctx, issues)
	sort.Slice(candidates, func(i, j int) bool {
		if cmp := candidates[i].MaxRate.Cmp(candidates[j].MaxRate); cmp != 0 {
			return cmp > 0
		}
		return candidates[i].DiscountID.Hex() < candidates[j].DiscountID.Hex()
	})
	if len(candidates) > maxPrivateDiscountsPerFill {
		candidates = candidates[:maxPrivateDiscountsPerFill]
	}

	type resolution struct {
		quote  *liquidlane.FillQuote
		signed *discounts.Signed
	}
	resolutions := make([]resolution, len(candidates))
	g, resolveCtx := errgroup.WithContext(ctx)
	g.SetLimit(maxConcurrentResolutions)
	for i, candidate := range candidates {
		g.Go(func() error {
			if candidate.DiscountID == nil {
				observability.Log(resolveCtx).V(1).Info("private discounts: ignored advertised candidate without a discount ID",
					"routeId", candidate.ID)
				return nil
			}
			baseQuote, ok := baseByRoute[candidate.ID]
			if !ok {
				s.logInvalidDiscount(resolveCtx, candidate.DiscountID.Hex(),
					errors.Errorf("route %s has no direct fill quote to discount", candidate.ID))
				return nil
			}
			selection := discounts.Selection{
				DiscountID: *candidate.DiscountID,
				Adapter:    candidate.Adapter, TokenIn: candidate.TokenIn,
			}
			resolved, resolveErr := s.discounts.Resolve(resolveCtx, candidate.DiscountID.Hex(), "")
			if resolveErr != nil {
				observability.ErrorUnlessCanceled(
					resolveCtx, resolveErr, "private discounts: resolve", "discountId", candidate.DiscountID.Hex())
				return nil
			}
			signed, validateErr := discounts.ParseAndValidate(resolved, selection, baseQuote, now)
			if validateErr != nil {
				s.logInvalidDiscount(resolveCtx, candidate.DiscountID.Hex(), validateErr)
				return nil
			}
			maxAmountOut := liquidlane.AmountOutAfterDiscount(baseQuote.GrossAmountOut, signed.Terms.Discount)
			if maxAmountOut.Sign() <= 0 {
				s.logInvalidDiscount(resolveCtx, candidate.DiscountID.Hex(), errors.Errorf(
					"discount %s leaves no output from gross amount out %s", signed.Terms.Discount, baseQuote.GrossAmountOut))
				return nil
			}
			candidate.ValidUntil = discounts.ValidUntil(signed)
			quote := &liquidlane.FillQuote{
				Inventory:      candidate.Inventory,
				AmountIn:       liquidlane.CloneBig(baseQuote.AmountIn),
				GrossAmountOut: liquidlane.CloneBig(baseQuote.GrossAmountOut),
				MaxAmountOut:   maxAmountOut,
				MinDiscount:    liquidlane.CloneBig(baseQuote.MinDiscount),
			}
			resolutions[i] = resolution{quote: quote, signed: signed}
			return nil
		})
	}
	_ = g.Wait()
	quotes := make([]liquidlane.FillQuote, 0, len(candidates))
	resolvedByID := make(map[common.Hash]*discounts.Signed, len(candidates))
	for _, resolution := range resolutions {
		if resolution.quote == nil || resolution.signed == nil {
			continue
		}
		quotes = append(quotes, *resolution.quote)
		resolvedByID[resolution.signed.DiscountID] = resolution.signed
	}
	return quotes, resolvedByID
}

func (s *Solver) logInvalidDiscount(ctx context.Context, discountID string, err error) {
	observability.Log(ctx).V(1).Info(
		"private discounts: ignored", "discountId", discountID, "error", err.Error())
}

func (s *Solver) logDiscountIssues(ctx context.Context, issues []discounts.OfferIssue) {
	for _, issue := range issues {
		s.logInvalidDiscount(ctx, issue.DiscountID, issue.Err)
	}
}
