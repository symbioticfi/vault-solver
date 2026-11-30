package filler

import (
	"context"
	"time"

	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/transaction"

	"github.com/symbioticfi/vault-solver/internal/observability"
)

// RunAwardBatches refreshes open awards while their independent transaction
// tickets are active. next promotes each selected award's reservation before
// sizing another, so they can draw on the same account without double spending.
func (e *Engine) RunAwardBatches(ctx context.Context, sender transaction.ExecutionGroupSender, next func(context.Context, int) ([]*Intent, error)) error {
	if err := e.Initialize(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	var done <-chan bool
	defer func() {
		if done != nil {
			<-done
		}
	}()
	for ctx.Err() == nil {
		limit := 0
		if sender != nil && done == nil && !e.Stalled() {
			limit = transaction.MaxExecutionGroup
		}
		intents, err := func() (_ []*Intent, err error) {
			poll, end := tracer.Start(ctx, e.Name+".poll", observability.AttrSolver.String(e.Name))
			defer func() { end(err) }()
			return next(poll, limit)
		}()
		if err != nil && ctx.Err() == nil {
			observability.Log(ctx).Error(err, "Merkle award iteration failed")
		}
		if len(intents) != 0 {
			finished := make(chan bool, 1)
			done = finished
			go func() { finished <- e.submitAwards(ctx, sender, intents) }()
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		case included := <-done:
			done = nil
			if !included {
				select {
				case <-ctx.Done():
				case <-ticker.C:
				}
			}
		}
	}
	return ctx.Err()
}

func (e *Engine) submitAwards(ctx context.Context, sender transaction.ExecutionGroupSender, intents []*Intent) bool {
	requests := make([]transaction.ExecutionRequest, 0, len(intents))
	active := make([]*Intent, 0, len(intents))
	for _, intent := range intents {
		if !time.Now().Before(intent.Deadline) {
			e.Spends.Release(intent.OrderID)
			continue
		}
		active = append(active, intent)
		requests = append(requests, transaction.ExecutionRequest{To: e.Workflow.Filler, Data: intent.Data, Deadline: intent.Deadline})
	}
	if len(requests) == 0 {
		return false
	}
	submit, cancel := context.WithTimeout(ctx, OperationTimeout)
	tickets, err := sender.SubmitGroup(submit, requests)
	cancel()
	if err != nil {
		for _, intent := range active {
			e.Spends.Release(intent.OrderID)
		}
		observability.ErrorUnlessCanceled(ctx, e.Workflow.Explain(err), "Merkle award group submission failed")
		return false
	}
	if len(tickets) != len(active) {
		e.stalled.Store(true)
		observability.Log(ctx).Error(ErrLaneStalled, "fill sender returned the wrong number of award tickets")
		return false
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	remaining, included := len(active), false
	for remaining > 0 && ctx.Err() == nil {
		for i, ticket := range tickets {
			intent := active[i]
			if intent == nil || !e.pollAward(ctx, intent, ticket, &included) {
				continue
			}
			active[i] = nil
			remaining--
		}
		if remaining > 0 {
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
		}
	}
	return included
}

func (e *Engine) pollAward(ctx context.Context, intent *Intent, ticket transaction.ExecutionTicket, included *bool) bool {
	log := observability.Log(ctx).WithValues("orderId", intent.OrderID)
	result, err := ticket.Poll(ctx)
	switch {
	case result != nil:
		reconcile, cancel := context.WithTimeout(ctx, OperationTimeout)
		_, err = e.finalize(reconcile, intent, result)
		cancel()
		if err != nil {
			e.stalled.Store(true)
			log.Error(err, "invalid fill receipt; award remains reserved")
		}
		*included = true
	case ticket.Busy():
		if errors.Is(err, transaction.ErrStopped) && ctx.Err() == nil {
			e.stalled.Store(true)
			log.Error(ErrLaneStopped, "fill receipt unavailable; award remains reserved")
			return true
		}
		if err != nil && !errors.Is(err, transaction.ErrNonceConsumed) && ctx.Err() == nil {
			log.Error(e.Workflow.Explain(err), "Merkle fill poll failed")
		}
		return false
	case ticket.Signed():
		e.stalled.Store(true)
		log.Error(ErrLaneStalled, "fill receipt unavailable; award remains reserved")
	default:
		e.Spends.Release(intent.OrderID)
		if err != nil && !errors.Is(err, transaction.ErrBusy) && ctx.Err() == nil {
			log.Error(e.Workflow.Explain(err), "Merkle fill submission failed")
		}
	}
	return true
}
