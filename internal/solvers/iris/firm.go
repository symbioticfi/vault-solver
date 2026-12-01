package iris

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"math/big"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
	"github.com/symbioticfi/merkle-executor/sdk/transaction"
)

const (
	firmQueueSize = 32
	firmBatchSize = 8
)

type firmPlan struct {
	candidate

	call recipes.RoutedExecution
}

func (s *Solver) awaitFirmQuote(ctx context.Context, body quoteRequest, quote func(context.Context) (quoteResponse, error)) (quoteResponse, error) {
	// The coordinator assigns a quote ID per call and the signature covers the loan terms.
	keyBody := body
	keyBody.QuoteID = ""
	encoded, err := json.Marshal(keyBody)
	if err != nil {
		return quoteResponse{}, errors.Errorf("encode firm request key: %w", err)
	}
	key := string(encoded)
	results := s.firmAttempts.DoChan(key, func() (any, error) {
		if response, ok := s.recentFirmQuote(key); ok {
			return response, nil
		}
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.cfg.Timing.ResponseBudget)
		defer cancel()
		response, err := quote(work)
		if err == nil {
			s.rememberFirmQuote(key, response)
		}
		return response, err
	})
	select {
	case result := <-results:
		quoted, _ := result.Val.(quoteResponse)
		quoted.QuoteID = body.QuoteID
		return quoted, result.Err
	case <-ctx.Done():
		return quoteResponse{}, declineWith("deadline_missed", "waiting for signing: %v", context.Cause(ctx))
	}
}

type confirmedFirmReply struct {
	response quoteResponse
	deadline uint64
}

func (s *Solver) recentFirmQuote(key string) (quoteResponse, bool) {
	s.firmMu.Lock()
	defer s.firmMu.Unlock()
	reply, ok := s.firmReplies[key]
	return reply.response, ok && s.cfg.Timing.fresh(time.Now(), reply.deadline)
}

func (s *Solver) rememberFirmQuote(key string, response quoteResponse) {
	deadline, err := strconv.ParseUint(response.Deadline, 10, 64)
	if err != nil {
		return
	}

	s.firmMu.Lock()
	defer s.firmMu.Unlock()
	now := time.Now()
	maps.DeleteFunc(s.firmReplies, func(_ string, reply confirmedFirmReply) bool {
		return !s.cfg.Timing.fresh(now, reply.deadline)
	})
	if !s.cfg.Timing.fresh(now, deadline) || len(s.firmReplies) >= firmQueueSize {
		return
	}
	if s.firmReplies == nil {
		s.firmReplies = make(map[string]confirmedFirmReply)
	}
	s.firmReplies[key] = confirmedFirmReply{response: response, deadline: deadline}
}

func (s *Solver) firmQuote(ctx context.Context, r request, eligible []candidate) (quoteResponse, error) {
	result, err := s.firmQueue.Send(ctx, eligible)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return quoteResponse{}, declineWith("deadline_missed", "waiting for signing: %v", err)
		}
		return quoteResponse{}, err
	}
	receipt, err := signedReceipt(result.Transaction)
	if err != nil {
		if receipt != nil {
			call := recipes.ExecutorCall{Executor: result.Request.To, Data: result.Request.Data}
			return quoteResponse{}, declineWith("signature_reverted", "%s", s.minedRevert(ctx, call, receipt.BlockNumber))
		}
		return quoteResponse{}, err
	}
	market, q := result.Value.market, result.Value.quote
	deadline := q.Deadline.Uint64()
	respondAt := s.cfg.Timing.respondAt(deadline)
	if wait := time.Until(respondAt); wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return quoteResponse{}, declineWith("deadline_missed", "waiting to return signed quote: %v", context.Cause(ctx))
		}
	}
	windowEnds := respondAt.Add(s.cfg.Timing.DeadlineWindow)
	verify, cancel := context.WithDeadline(ctx, windowEnds)
	defer cancel()
	err = s.confirm(verify, market, q, receipt)
	if verify.Err() != nil {
		return quoteResponse{}, declineWith("deadline_missed", "checking the signing block: %v", verify.Err())
	}
	if err != nil {
		return quoteResponse{}, err
	}
	if now := time.Now(); !s.cfg.Timing.fresh(now, deadline) {
		return quoteResponse{}, declineWith("deadline_missed", "quote deadline %d is no longer fresh at %d", deadline, now.Unix())
	}
	return newQuoteResponse(r, market, q, false), nil
}

// openFirm chooses the quote deadline once the SDK grants the signing lane.
func (s *Solver) openFirm(ctx context.Context) (transaction.BatchWindow[[]candidate, firmPlan], error) {
	timing := s.cfg.Timing
	var head *types.Header
	var slot time.Time
	var deadline uint64
	for {
		parent, err := s.chain.HeaderByNumber(ctx, nil)
		if err != nil {
			return transaction.BatchWindow[[]candidate, firmPlan]{}, errors.Errorf("read head: %w", err)
		}
		if parent == nil || parent.Number == nil || !parent.Number.IsUint64() {
			return transaction.BatchWindow[[]candidate, firmPlan]{}, errors.New("invalid signing head")
		}
		now := time.Now()
		nextSlot := time.Unix(int64(parent.Time), 0).Add(timing.BlockTime)
		inclusion, expiry := timing.schedule(now, parent.Time)
		if inclusion == uint64(nextSlot.Unix()) {
			head, slot, deadline = parent, nextSlot, expiry
			break
		}

		// A later slot needs a fresh parent. Empty slots do not advance block numbers.
		timer := time.NewTimer(max(nextSlot.Sub(now), timing.SubmitLead/10, time.Millisecond))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return transaction.BatchWindow[[]candidate, firmPlan]{}, ctx.Err()
		}
	}
	windowEnds := slot.Add(timing.DeadlineWindow)
	return transaction.BatchWindow[[]candidate, firmPlan]{
		SubmitBy: slot,
		BatchBy:  slot.Add(-timing.SubmitLead / 2),
		Prepare: func(ctx context.Context, eligible []candidate) (firmPlan, error) {
			return s.planFirm(ctx, eligible, head, deadline)
		},
		Build: func(ctx context.Context, plans []firmPlan) (transaction.Request, error) {
			calls := make([]recipes.RoutedExecution, len(plans))
			for i, plan := range plans {
				calls[i] = plan.call
			}
			call, err := recipes.BatchRoutedExecutions(ctx, s.chain, calls, s.signer, head.Number, cmp.Or(s.maxGas, params.MaxTxGas))
			if err != nil {
				return transaction.Request{}, err
			}
			return transaction.Request{
				To: call.Executor, Data: call.Data, Deadline: windowEnds, Label: "iris_sign", Solver: Name,
				OptimizeAccessList: true,
				Bundle:             transaction.BundleTarget{BlockNumber: head.Number.Uint64() + 1, Latest: windowEnds},
				ConfirmAtInclusion: true,
			}, nil
		},
		Release: func(plan firmPlan) { s.releaseBond(plan.quote) },
	}, nil
}

func (s *Solver) planFirm(ctx context.Context, eligible []candidate, head *types.Header, deadline uint64) (firmPlan, error) {
	nonce, err := randomNonce()
	if err != nil {
		return firmPlan{}, err
	}
	passing, err := s.preflight(ctx, eligible, head.Number, false)
	if err != nil {
		return firmPlan{}, err
	}
	for i := range passing {
		passing[i].quote.Deadline, passing[i].quote.Nonce = new(big.Int).SetUint64(deadline), nonce
	}
	chosen, call, err := s.prepareCheapest(ctx, passing)
	if err != nil {
		return firmPlan{}, err
	}
	s.reserve(chosen.quote)
	return firmPlan{candidate: chosen, call: recipes.RoutedExecution{
		Call: call, ThroughAccessManager: chosen.market.prepared.Snapshot.Caller != s.signer,
	}}, nil
}
