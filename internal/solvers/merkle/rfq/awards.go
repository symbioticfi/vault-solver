package rfq

import (
	"context"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/rfqbackend"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solvers/merkle/filler"
)

// The RFQ loop plans awards while the fill worker tracks its receipt.
func (s *Solver) pollAwards(ctx context.Context, forSubmission bool) (*filler.Intent, error) {
	return s.pollAwardsWithin(ctx, forSubmission, filler.OperationTimeout)
}

func (s *Solver) pollAwardsWithin(ctx context.Context, forSubmission bool, budget time.Duration) (*filler.Intent, error) {
	limit := 0
	if forSubmission {
		limit = 1
	}
	intents, err := s.pollAwardBatchWithin(ctx, limit, false, budget)
	if len(intents) == 0 {
		return nil, err
	}
	return intents[0], err
}

func (s *Solver) pollAwardBatch(ctx context.Context, limit int) ([]*filler.Intent, error) {
	return s.pollAwardBatchWithin(ctx, limit, true, filler.OperationTimeout)
}

func (s *Solver) pollAwardBatchWithin(ctx context.Context, limit int, promote bool, budget time.Duration) ([]*filler.Intent, error) {
	refresh, cancelRefresh := context.WithTimeout(ctx, budget)
	defer cancelRefresh()
	rows, err := s.backend.orders(refresh, strings.ToLower(s.Workflow.Filler.Hex()))
	if err != nil {
		return nil, err
	}
	polledAt := time.Now()
	open := make(map[string]bool, len(rows))
	var queued, unreserved []rfqbackend.OrdersResponseOrdersInner
	pending := s.Pending()
	log := observability.Log(refresh)
	for _, row := range rows {
		id := row.OrderId
		switch {
		case id == "":
			log.Error(errors.New("awarded order has no orderId"), "RFQ award skipped", "quoteId", row.QuoteId)
			continue
		case open[id]:
			log.V(1).Info("RFQ award skipped", "orderId", id, "reason", "repeated in the awarded orders feed")
			continue
		}
		open[id] = true
		switch {
		case pending != nil && id == pending.OrderID || s.Spends.InFlight(id):
			log.V(1).Info("RFQ award not planned", "orderId", id, "reason", "its fill owns the signer lane")
			continue
		case s.Spends.Finalized(id):
			log.V(1).Info("RFQ award not planned", "orderId", id, "reason", "already settled by this lane")
			continue
		}
		queued = append(queued, row)
		if !s.Spends.Queued(id) {
			unreserved = append(unreserved, row)
		}
	}
	for id := range s.lastOpen {
		if !open[id] && s.Spends.Queued(id) {
			log.Info("RFQ award reservation released", "orderId", id, "reason", "order left the awarded orders feed")
		}
	}
	s.lastOpen = open
	s.Spends.PruneQueued(open)
	maps.DeleteFunc(s.skipped, func(pass awardPass, _ string) bool { return !open[pass.orderID] })
	if len(queued) == 0 {
		return nil, s.markAwardRefresh(refresh, polledAt)
	}

	observed, err := s.Observe(refresh)
	if err != nil {
		return nil, err
	}
	var listed *discounts.List
	var refreshErr error
	if len(unreserved) != 0 {
		listed, refreshErr = s.awardDiscounts(refresh)
		if refreshErr == nil {
			_, refreshErr = s.planAwards(refresh, unreserved, listed.Discounts, observed, true)
		}
	}
	if refreshErr == nil {
		refreshErr = s.markAwardRefresh(refresh, polledAt)
	}
	cancelRefresh()
	if limit == 0 || ctx.Err() != nil {
		return nil, errors.Join(refreshErr, ctx.Err())
	}
	prepare, cancelPrepare := context.WithTimeout(ctx, budget)
	defer cancelPrepare()
	if listed == nil {
		listed, err = s.awardDiscounts(prepare)
		if err != nil {
			return nil, errors.Join(refreshErr, err)
		}
	}
	intents, prepareErr := s.planAwardList(prepare, queued, listed.Discounts, observed, false, promote, limit)
	return intents, errors.Join(refreshErr, prepareErr)
}

func (s *Solver) awardDiscounts(ctx context.Context) (*discounts.List, error) {
	listed, err := s.backend.listDiscounts(ctx)
	if err != nil {
		return nil, err
	}
	if listed == nil {
		return nil, errors.New("missing connector discount inventory")
	}
	return listed, nil
}

func (s *Solver) markAwardRefresh(ctx context.Context, polledAt time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.lastAwardRefresh.Store(&polledAt)
	if s.observeOrderPoll != nil {
		s.observeOrderPoll(polledAt)
	}
	return nil
}

// logSkip says why an awarded order was left unfilled at Info, which a skipped award always
// deserves, but only when the failed check changes: every poll repeats it otherwise.
func (s *Solver) logSkip(ctx context.Context, pass awardPass, reason string) {
	log := observability.Log(ctx)
	if key := reasonKey(reason); s.skipped[pass] == key {
		log = log.V(1)
	} else {
		if s.skipped == nil {
			s.skipped = make(map[awardPass]string)
		}
		s.skipped[pass] = key
	}
	log.Info("RFQ award skipped", "orderId", pass.orderID, "reserve", pass.reserve, "reason", reason)
}

var reasonValues = regexp.MustCompile(`0x[0-9a-fA-F]+|[0-9][0-9a-zA-Zµ.]*`)

// reasonKey names the failed check without the amounts, times and durations it compared, which
// tick with the clock and the inventory; hex addresses stay, so a changed route set still counts.
func reasonKey(reason string) string {
	return reasonValues.ReplaceAllStringFunc(reason, func(value string) string {
		if strings.HasPrefix(value, "0x") {
			return value
		}
		return "#"
	})
}

func (s *Solver) planAwards(ctx context.Context, rows []rfqbackend.OrdersResponseOrdersInner, listed []discounts.ListItem, observed filler.Observation, reserve bool) (*filler.Intent, error) {
	intents, err := s.planAwardList(ctx, rows, listed, observed, reserve, false, 1)
	if len(intents) == 0 {
		return nil, err
	}
	return intents[0], err
}

func (s *Solver) planAwardList(ctx context.Context, rows []rfqbackend.OrdersResponseOrdersInner, listed []discounts.ListItem, observed filler.Observation, reserve, promote bool, limit int) ([]*filler.Intent, error) {
	price := s.prices.reader(observed.BlockHash, func(ctx context.Context, offers []discounts.ListItem) ([]liquidlane.Inventory, error, error) {
		return s.InventoryAt(ctx, offers, observed.BlockNumber)
	})
	var intents []*filler.Intent
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return intents, err
		}
		intent, err := s.planAward(ctx, row, listed, observed, reserve, price)
		if err != nil {
			if ctx.Err() != nil {
				return intents, ctx.Err()
			}
			s.logSkip(ctx, awardPass{row.OrderId, reserve}, err.Error())
			continue
		}
		delete(s.skipped, awardPass{row.OrderId, reserve})
		if intent != nil {
			if err := ctx.Err(); err != nil {
				return intents, err
			}
			if promote {
				if err := s.Spends.Reserve(intent.OrderID, intent.Spend); err != nil {
					s.logSkip(ctx, awardPass{row.OrderId, reserve}, err.Error())
					continue
				}
			}
			intents = append(intents, intent)
			if len(intents) == limit {
				break
			}
		}
	}
	return intents, ctx.Err()
}
