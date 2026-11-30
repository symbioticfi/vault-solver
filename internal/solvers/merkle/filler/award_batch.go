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
	return runFillLoop(ctx, e, func(ctx context.Context, idle bool) ([]*Intent, error) {
		limit := 0
		if sender != nil && idle && !e.Stalled() {
			limit = transaction.MaxExecutionGroup
		}
		return next(ctx, limit)
	}, func(ctx context.Context, intents []*Intent) (<-chan bool, error) {
		if len(intents) == 0 {
			return nil, nil
		}
		done := make(chan bool, 1)
		go func() { done <- e.submitAwards(ctx, sender, intents) }()
		return done, nil
	})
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

	// Each SDK ticket owns one receipt. Wait independently so a slow receipt or
	// revert replay cannot delay reconciling another award in this group.
	done := make(chan bool, len(tickets))
	for i, ticket := range tickets {
		go func() { done <- e.trackAward(ctx, active[i], ticket) }()
	}
	var included bool
	for range tickets {
		included = <-done || included
	}
	return included
}

func (e *Engine) trackAward(ctx context.Context, intent *Intent, ticket transaction.ExecutionTicket) bool {
	log := observability.Log(ctx).WithValues("orderId", intent.OrderID)
	if !ticket.Signed() {
		_, err := ticket.Poll(ctx)
		e.Spends.Release(intent.OrderID)
		if err != nil && !errors.Is(err, transaction.ErrBusy) && ctx.Err() == nil {
			log.Error(e.Workflow.Explain(err), "Merkle fill submission failed")
		}
		return false
	}
	outcome, err := e.await(ctx, func() *Intent { return intent }, ticket)
	if errors.Is(err, ErrLaneStopped) && ctx.Err() == nil {
		e.stalled.Store(true)
		log.Error(err, "Merkle fill tracking stopped")
	}
	return outcome != nil
}
