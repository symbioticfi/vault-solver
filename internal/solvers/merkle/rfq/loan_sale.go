package rfq

import (
	"context"

	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
	"github.com/symbioticfi/vault-solver/internal/solvers/merkle/filler"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/morpho"
)

// SellForLoan plans, signs and simulates a sale for a borrower to send. Its liquidity stays held until the sale expires.
// It runs beside the award loop and shares only the spend ledger with it.
func (s *Solver) SellForLoan(ctx context.Context, request morpho.Request) (sale *morpho.Sale, err error) {
	if !s.tokenPolicy.Allows(request.TokenIn) {
		return nil, errors.Errorf("%w: token policy disallows input token %s", morpho.ErrDeclined, request.TokenIn.Hex())
	}
	observed, err := s.Observe(ctx)
	if err != nil {
		return nil, err
	}
	sale, err = s.Loans.Prepare(ctx, request, s.Workflow.Filler, observed.Chain)
	if err != nil {
		return nil, err
	}
	listed, err := s.awardDiscounts(ctx)
	if err != nil {
		return nil, err
	}
	price := func(ctx context.Context, offers []discounts.ListItem) ([]liquidlane.Inventory, error, error) {
		return s.InventoryAt(ctx, offers, observed.BlockNumber)
	}
	id := sale.HoldID()
	defer func() {
		if err != nil {
			s.Spends.ReleaseHold(id)
		}
	}()
	var intent *filler.Intent
	// Held before the slow build, so that no award takes the same liquidity meanwhile.
	for _, reserve := range []bool{true, false} {
		if intent, err = s.planOrder(ctx, id, sale.Order, nil, sale, listed.Discounts, observed, reserve, price); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.Errorf("%w: %w", morpho.ErrDeclined, err)
		}
	}
	// The build can settle on other routes than those held for it.
	intent.Spend.Hold = true
	return sale, s.Spends.ReserveQueued(id, intent.Spend)
}
