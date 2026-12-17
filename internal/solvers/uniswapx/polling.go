package uniswapx

import (
	"context"
	"fmt"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/go-logr/logr"
	"go.opentelemetry.io/otel/trace"

	"github.com/symbioticfi/vault-solver/internal/observability"
)

func (s *Solver) orderLoop(ctx context.Context, out chan<- *resolvedOrder) error {
	defer close(out)
	ticker := time.NewTicker(s.cfg.OrderServer.PollInterval)
	defer ticker.Stop()
	var polls observability.Retries
	for {
		if err := s.pollOrders(ctx, out); err == nil {
			polls.Ok(ctx)
		} else if !errors.Is(err, context.Canceled) {
			polls.Fail(ctx, err, "order poll failed")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *Solver) pollOrders(ctx context.Context, out chan<- *resolvedOrder) error {
	var pollErrs []error
	if s.cfg.OrderServer.Sources.ExclusiveV2 {
		timer := observability.StartOperation(s.operations.exclusiveOrderPoll)
		outcome := observability.ExternalOperationError
		now, err := s.pollSource(ctx, orderSourceExclusiveV2, &s.cfg.Executor, out)
		if err != nil {
			if !now.IsZero() {
				outcome = observability.ExternalOperationDegraded
			}
			s.markExclusiveStateUnknown()
			s.observePoll(string(orderSourceExclusiveV2), "failed")
			pollErrs = append(pollErrs, err)
		} else if err := s.reconcileExclusivePoll(ctx, now); err != nil {
			s.markExclusiveStateUnknown()
			s.observePoll(string(orderSourceExclusiveV2), "failed")
			pollErrs = append(pollErrs, err)
		} else {
			outcome = observability.ExternalOperationSuccess
			s.recordExclusivePollSuccess(time.Now())
			s.observePoll(string(orderSourceExclusiveV2), "ok")
		}
		timer.Finish(ctx, outcome)
	}
	if s.cfg.OrderServer.Sources.PublicV2 {
		timer := observability.StartOperation(s.operations.publicOrderPoll)
		outcome := observability.ExternalOperationError
		now, err := s.pollSource(ctx, orderSourcePublicV2, nil, out)
		if err != nil {
			if !now.IsZero() {
				outcome = observability.ExternalOperationDegraded
			}
			pollErrs = append(pollErrs, err)
			s.observePoll(string(orderSourcePublicV2), "failed")
		} else {
			outcome = observability.ExternalOperationSuccess
			s.observePoll(string(orderSourcePublicV2), "ok")
		}
		timer.Finish(ctx, outcome)
	}
	return errors.Join(pollErrs...)
}

func (s *Solver) reconcileExclusivePoll(ctx context.Context, now time.Time) error {
	if s.exclusiveStateUnknown.Load() {
		if err := s.recoverRecentExclusive(ctx, now); err != nil {
			return err
		}
	}
	if err := s.sweepExclusive(ctx, now); err != nil {
		return errors.Errorf("reconcile exclusive orders: %w", err)
	}
	return nil
}

func (s *Solver) recoverRecentExclusive(ctx context.Context, now time.Time) error {
	startup := s.lastExclusivePoll.Load() == 0
	lookback := s.exclusiveRecoveryLookback()
	createdAfter := now.Add(-lookback)
	entries, err := s.orders.recentOrders(ctx, s.chainID, s.cfg.Executor, createdAfter)
	for _, entry := range entries {
		if entry.OrderStatus == orderStatusOpen {
			continue
		}
		obligation, obligationErr := exclusiveObligationFromEntry(entry, s.cfg, s.chainID)
		if obligationErr != nil {
			if errors.Is(obligationErr, errDifferentExclusiveFiller) {
				observability.Log(ctx).V(1).Info("recent exclusive order not tracked",
					"orderHash", entry.OrderHash, "reason", obligationErr.Error())
				continue
			}
			return errors.Errorf(
				"track terminal exclusive order %q: %w",
				entry.OrderHash,
				obligationErr,
			)
		}
		obligation.recoveredAtStart = startup
		s.trackExclusiveObligation(obligation, entry.QuoteID, now)
	}
	observability.Log(ctx).V(1).Info(
		"recent exclusive history reconciled",
		"orders", len(entries),
		"createdAfter", createdAfter.Unix(),
		"startup", startup,
	)
	if err != nil {
		return errors.Errorf("poll recent exclusive orders: %w", err)
	}
	return nil
}

func (s *Solver) exclusiveRecoveryLookback() time.Duration {
	return max(time.Hour, 2*s.cfg.Breaker.Window)
}

// pollSource roots one uniswapx.orders.poll trace per poll and spans each accepted order under it.
func (s *Solver) pollSource(
	ctx context.Context,
	source orderSource,
	filler *common.Address,
	out chan<- *resolvedOrder,
) (now time.Time, err error) {
	ctx, end := tracer.Start(ctx, "uniswapx.orders.poll")
	defer func() { end(err) }()

	entries, err := s.orders.openOrders(ctx, s.chainID, filler)
	if err != nil && len(entries) == 0 {
		return time.Time{}, errors.Errorf("poll %s orders: %w", source, err)
	}
	observability.Log(ctx).V(1).Info(
		"orders polled",
		"source", source,
		"orders", len(entries),
		"partialError", err != nil,
	)
	now, nowErr := s.reader.latestBlockTime(ctx)
	if nowErr != nil {
		return time.Time{}, errors.Errorf("read chain time for %s orders: %w", source, nowErr)
	}
	for _, entry := range entries {
		order, parseErr := parseAndResolveOrder(entry, source, s.cfg, s.chainID, now)
		if parseErr != nil {
			if source == orderSourceExclusiveV2 {
				obligation, obligationErr := exclusiveObligationFromEntry(entry, s.cfg, s.chainID)
				if obligationErr != nil {
					return now, errors.Errorf(
						"rejected exclusive order %q cannot be tracked: parse: %v; obligation: %w",
						entry.OrderHash,
						parseErr,
						obligationErr,
					)
				}
				obligation.liveObserved = true
				if s.trackExclusiveObligation(obligation, entry.QuoteID, now) {
					s.observeExclusiveWin()
				}
			}
			observability.Log(ctx).V(1).Info("order rejected", "error", parseErr, "source", source,
				"orderHash", entry.OrderHash, "quoteId", entry.QuoteID)
			continue
		}
		if s.trackExclusive(order, now) {
			s.observeExclusiveWin()
			s.observeAward(ctx, order)
		}
		if skip := s.claimSkip(order.Hash, now); skip != "" {
			observability.Log(ctx).V(1).Info(
				"order skipped",
				"reason", skip,
				"source", source,
				"orderHash", order.Hash.Hex(),
				"quoteId", order.QuoteID,
			)
			continue
		}
		if trackErr := s.trackOrder(ctx, order, out); trackErr != nil {
			s.endFillPlanning()
			s.retry(order.Hash, now, false)
			return time.Time{}, trackErr
		}
	}
	if err != nil {
		return now, errors.Errorf("poll %s orders: %w", source, err)
	}
	return now, nil
}

// trackOrder spans an accepted order from claim to enqueue, links it back to the quote that won it
// (spec §12), and rides its span context on the order so the fill continues this trace.
func (s *Solver) trackOrder(ctx context.Context, order *resolvedOrder, out chan<- *resolvedOrder) (err error) {
	ctx, end, quoteTraceID := tracer.StartLinkedKey(ctx, s.links, order.QuoteID, "uniswapx.order.track",
		observability.AttrOrderHash.String(order.Hash.Hex()),
		observability.AttrQuoteID.String(order.QuoteID),
	)
	defer func() { end(err) }()

	// The fill runs on a context rebuilt from order.span, where the linked trace cannot be
	// recovered from the span alone, so the order carries it.
	order.quoteTraceID = quoteTraceID
	order.span = trace.SpanContextFromContext(ctx)
	observability.Log(ctx).V(1).Info(
		"order queued for fill",
		"source", order.Source,
		"orderHash", order.Hash.Hex(),
		"quoteId", order.QuoteID,
		"tokenIn", order.TokenIn.Hex(),
		"tokenOut", order.TokenOut.Hex(),
		"amountIn", order.AmountIn.String(),
		"amountOut", order.AmountOut.String(),
		"deadline", order.Deadline,
	)
	select {
	case out <- order:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// orderLogger is the solver logger for one accepted order, carrying the trace id of the quote the
// order was awarded from when the poll linked one (spec §12). The order's span context rides on the
// order itself, but the quote's trace cannot be derived from it, so the poll records it there too.
func (s *Solver) orderLogger(order *resolvedOrder) logr.Logger {
	return observability.WithQuoteTrace(s.log, order.quoteTraceID)
}

// orderContext rebuilds the context one accepted order's fill runs on: its track span, so the fill
// continues that trace, and the order's quote-linked logger, so every line below carries both.
func (s *Solver) orderContext(ctx context.Context, order *resolvedOrder) context.Context {
	return observability.WithLogger(trace.ContextWithSpanContext(ctx, order.span), s.orderLogger(order))
}

func (s *Solver) recordExclusivePollSuccess(now time.Time) {
	wasUnknown := s.exclusiveStateUnknown.Swap(false)
	timestamp := now.Unix()
	s.lastExclusivePoll.Store(timestamp)
	if wasUnknown {
		s.requestQuoteRefresh()
	}
}

func (s *Solver) claim(hash common.Hash, now time.Time) bool { return s.claimSkip(hash, now) == "" }

// claimSkip claims hash for fill planning, or names why it is not claimable now.
func (s *Solver) claimSkip(hash common.Hash, now time.Time) string {
	s.stateMu.Lock()
	defer s.stateMu.Unlock()
	for key, filledAt := range s.filled {
		if now.Sub(filledAt) > time.Hour {
			delete(s.filled, key)
		}
	}
	for key, retryAt := range s.retryAt {
		if now.Sub(retryAt) > time.Hour {
			delete(s.retryAt, key)
			delete(s.attempts, key)
			delete(s.ownedFillAttempts, key)
		}
	}
	if filledAt, exists := s.filled[hash]; exists {
		return fmt.Sprintf("order already completed at %d", filledAt.Unix())
	}
	if s.inFlight[hash] {
		return "order fill already in flight"
	}
	if retryAt, exists := s.retryAt[hash]; exists && retryAt.After(now) {
		return fmt.Sprintf("order retry scheduled at %d, now %d", retryAt.Unix(), now.Unix())
	}
	delete(s.retryAt, hash)
	s.beginFillPlanning()
	s.inFlight[hash] = true
	return ""
}

func (s *Solver) retry(hash common.Hash, now time.Time, failed bool) {
	s.stateMu.Lock()
	delete(s.inFlight, hash)
	backoff := s.cfg.OrderServer.PollInterval
	attempt := s.attempts[hash]
	if failed {
		attempt++
		s.attempts[hash] = attempt
		shift := min(attempt-1, 5)
		backoff *= time.Duration(1 << shift)
		backoff = min(backoff, 30*time.Second)
	}
	retryAt := now.Add(backoff)
	s.retryAt[hash] = retryAt
	s.stateMu.Unlock()
	s.log.V(1).Info(
		"order retry scheduled",
		"orderHash", hash.Hex(),
		"failed", failed,
		"attempt", attempt,
		"backoff", backoff,
		"retryAt", retryAt.Unix(),
	)
}

func (s *Solver) complete(hash common.Hash, now time.Time) {
	s.stateMu.Lock()
	delete(s.retryAt, hash)
	delete(s.inFlight, hash)
	delete(s.attempts, hash)
	delete(s.ownedFillAttempts, hash)
	s.filled[hash] = now
	s.stateMu.Unlock()
}

// observeAward makes a proven assignment self-contained even when the preceding HTTP trace was
// sampled out. Unsupported directions retain the existing coarse win signal, without pair detail.
func (s *Solver) observeAward(ctx context.Context, order *resolvedOrder) {
	if s.metrics != nil && s.metricPairSupported(order.TokenIn, order.TokenOut) {
		s.metrics.pairs.Assignment(s.chainID, order.TokenIn, order.TokenOut, "observed")
	}
	if !s.inventoryPairInScope(order.TokenIn, order.TokenOut, s.quoteState.Load()) {
		return
	}
	observability.Log(ctx).WithValues(s.tokenMetadata.PairLogFields(order.TokenIn, order.TokenOut)...).
		Info("exclusive quote awarded", "chainId", s.chainID, "orderHash", order.Hash.Hex(),
			"quoteId", order.QuoteID, "tokenIn", order.TokenIn.Hex(), "tokenOut", order.TokenOut.Hex(),
			"pairInScope", true, "pairScope", "directed_route", "pairScopeSource", "verified_inventory")
}
