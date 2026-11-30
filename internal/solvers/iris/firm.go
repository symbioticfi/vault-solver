package iris

import (
	"cmp"
	"context"
	"math/big"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/params"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/bindings/accessmanager"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
	"github.com/symbioticfi/merkle-executor/sdk/transaction"
)

const (
	firmQueueSize = 32
	firmBatchSize = 8
	lanePoll      = 50 * time.Millisecond
)

type firmJob struct {
	ctx      context.Context
	request  request
	eligible []candidate
	done     chan firmResult
}

type firmPlan struct {
	job    *firmJob
	market Market
	quote  Quote
	call   recipes.ExecutorCall
}

type firmResult struct {
	plan    firmPlan
	call    recipes.ExecutorCall
	receipt *types.Receipt
	err     error
}

func (s *Solver) firmQuote(ctx context.Context, r request, eligible []candidate) (quoteResponse, error) {
	job := &firmJob{ctx: ctx, request: r, eligible: eligible, done: make(chan firmResult, 1)}
	select {
	case s.firmQueue <- job:
	case <-ctx.Done():
		return quoteResponse{}, declineWith("deadline_missed", "waiting for signing: %v", context.Cause(ctx))
	}
	var result firmResult
	select {
	case result = <-job.done:
	case <-ctx.Done():
		return quoteResponse{}, declineWith("deadline_missed", "waiting for signing: %v", context.Cause(ctx))
	}
	if result.err != nil {
		if result.receipt != nil {
			return quoteResponse{}, declineWith("signature_reverted", "%s", s.minedRevert(ctx, result.call, result.receipt.BlockNumber))
		}
		return quoteResponse{}, result.err
	}
	market, q := result.plan.market, result.plan.quote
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
	err := s.confirm(verify, market, q, result.receipt)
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

// The worker owns admission and provisional reservations. A canceled HTTP request
// cannot discard an already submitted transaction or release its bond.
func (s *Solver) runFirm(ctx context.Context) {
	var deferred []*firmJob
	var job *firmJob
	for ctx.Err() == nil {
		job, deferred = s.nextFirm(ctx, deferred)
		if job == nil {
			return
		}
		if !s.waitFirmLane(ctx, job.ctx) {
			continue
		}
		retry := s.signFirmBatch(ctx, job, &deferred)
		deferred = append(retry, deferred...)
	}
}

func (s *Solver) nextFirm(ctx context.Context, deferred []*firmJob) (*firmJob, []*firmJob) {
	if len(deferred) != 0 {
		return deferred[0], deferred[1:]
	}
	select {
	case job := <-s.firmQueue:
		return job, deferred
	case <-ctx.Done():
		return nil, deferred
	}
}

func (s *Solver) waitFirmLane(ctx, work context.Context) bool {
	ticker := time.NewTicker(lanePoll)
	defer ticker.Stop()
	for ctx.Err() == nil && work.Err() == nil {
		if s.sender.LaneReady() {
			return true
		}
		select {
		case <-ticker.C:
		case <-work.Done():
		case <-ctx.Done():
		}
	}
	return false
}

func (s *Solver) signFirmBatch(ctx context.Context, first *firmJob, deferred *[]*firmJob) []*firmJob {
	headBy, ok := first.ctx.Deadline()
	if !ok {
		headBy = time.Now().Add(s.cfg.Timing.ResponseBudget)
	}
	work, cancelWork := context.WithDeadline(ctx, headBy)
	defer cancelWork()
	head, err := s.chain.HeaderByNumber(work, nil)
	if err != nil {
		first.done <- firmResult{err: errors.Errorf("read head: %w", err)}
		return nil
	}
	if head == nil || head.Number == nil || !head.Number.IsUint64() {
		first.done <- firmResult{err: errors.New("invalid signing head")}
		return nil
	}
	inclusion, deadline := s.cfg.Timing.schedule(time.Now(), head.Time)
	slot := time.Unix(int64(inclusion), 0)
	if !canSignFirm(first, slot) {
		first.done <- firmResult{err: declineWith("deadline_missed", "response budget ends before the next signing slot")}
		return nil
	}
	prepare, stopPreparing := context.WithDeadline(work, slot)
	plan, err := s.planFirm(prepare, first, head, deadline)
	stopPreparing()
	if err != nil {
		if !time.Now().Before(slot) && first.ctx.Err() == nil {
			return []*firmJob{first}
		}
		first.done <- firmResult{err: err}
		return nil
	}
	plans := []firmPlan{plan}
	s.reserve(plan.quote)
	call := plan.call
	batchBy := slot.Add(-s.cfg.Timing.SubmitLead / 2)
	for len(plans) < firmBatchSize && time.Now().Before(batchBy) {
		next := s.pollFirm(deferred)
		if next == nil {
			break
		}
		if !canSignFirm(next, slot) {
			next.done <- firmResult{err: declineWith("deadline_missed", "response budget ends before the next signing slot")}
			continue
		}
		memberCtx, cancelMember := context.WithDeadline(ctx, batchBy)
		member, err := s.planFirm(memberCtx, next, head, deadline)
		if err != nil {
			cancelMember()
			*deferred = append([]*firmJob{next}, *deferred...)
			break
		}
		candidate, err := s.combineFirm(memberCtx, head, plans, member)
		cancelMember()
		if err != nil {
			*deferred = append([]*firmJob{next}, *deferred...)
			break
		}
		plans, call = append(plans, member), candidate
		s.reserve(member.quote)
	}

	// Finish preparing before the target slot and bound the SDK's initial
	// submission by that same cutoff. The receipt can still arrive afterwards.
	if !time.Now().Before(slot) {
		return s.retryFirm(plans)
	}
	if !hasLiveFirm(plans) {
		s.retryFirm(plans)
		return nil
	}
	submit, cancel := context.WithDeadline(ctx, slot)
	defer cancel()
	req := transaction.Request{
		To: call.Executor, Data: call.Data, Deadline: slot.Add(s.cfg.Timing.DeadlineWindow), Label: "iris_sign", Solver: Name,
		FeeHistoryPolicy:   transaction.FeeHistoryPolicy{BlockCount: 20, RewardPercentile: 10, MaxPriorityFeeWei: 100_000_000},
		OptimizeAccessList: true,
		Bundle:             transaction.BundleTarget{BlockNumber: head.Number.Uint64() + 1, Latest: slot.Add(s.cfg.Timing.DeadlineWindow)},
		ConfirmAtInclusion: true,
	}
	results, accepted := s.sender.SendAsync(submit, req)
	if !accepted {
		return s.retryFirm(plans)
	}
	var result transaction.Result
	select {
	case result = <-results:
	case <-ctx.Done():
		return nil
	}
	if !result.Included() && !result.Uncertain() && errors.Is(result.Err, context.DeadlineExceeded) {
		return s.retryFirm(plans)
	}
	receipt, signErr := signedReceipt(result)
	for _, plan := range plans {
		if result.Reverted() || !result.Included() && !result.Uncertain() {
			s.releaseBond(plan.quote)
		}
		plan.job.done <- firmResult{plan: plan, call: call, receipt: receipt, err: signErr}
	}
	return nil
}

func (s *Solver) planFirm(ctx context.Context, job *firmJob, head *types.Header, deadline uint64) (firmPlan, error) {
	nonce, err := randomNonce()
	if err != nil {
		return firmPlan{}, err
	}
	passing, err := s.preflight(ctx, job.eligible, head.Number, false)
	if err != nil {
		return firmPlan{}, err
	}
	for i := range passing {
		passing[i].quote.Deadline, passing[i].quote.Nonce = new(big.Int).SetUint64(deadline), nonce
	}
	chosen, call, err := s.prepareCheapest(ctx, passing)
	return firmPlan{job: job, market: chosen.market, quote: chosen.quote, call: call}, err
}

func (s *Solver) pollFirm(deferred *[]*firmJob) *firmJob {
	if len(*deferred) != 0 {
		job := (*deferred)[0]
		*deferred = (*deferred)[1:]
		return job
	}
	select {
	case job := <-s.firmQueue:
		return job
	default:
		return nil
	}
}

func (s *Solver) combineFirm(ctx context.Context, head *types.Header, plans []firmPlan, next firmPlan) (recipes.ExecutorCall, error) {
	first := plans[0]
	direct := first.market.prepared.Snapshot.Caller == s.signer
	if first.call.Executor != next.call.Executor || direct != (next.market.prepared.Snapshot.Caller == s.signer) {
		return recipes.ExecutorCall{}, errors.New("different signing routes")
	}
	calls := make([][]byte, 0, len(plans)+1)
	for _, plan := range plans {
		calls = append(calls, plan.call.Data)
	}
	calls = append(calls, next.call.Data)
	var data []byte
	var err error
	if direct {
		data, err = recipes.Multicall(calls)
	} else {
		data, err = accessmanager.NewAccessManager().TryPackMulticall(calls)
	}
	if err != nil {
		return recipes.ExecutorCall{}, err
	}
	to := first.call.Executor
	_, err = s.chain.CallContract(ctx, ethereum.CallMsg{
		From: s.signer, To: &to, Data: data, Gas: cmp.Or(s.maxGas, params.MaxTxGas),
	}, head.Number)
	return recipes.ExecutorCall{Executor: to, Data: data}, err
}

func (s *Solver) retryFirm(plans []firmPlan) []*firmJob {
	jobs := make([]*firmJob, 0, len(plans))
	for _, plan := range plans {
		s.releaseBond(plan.quote)
		if plan.job.ctx.Err() == nil {
			jobs = append(jobs, plan.job)
		}
	}
	return jobs
}

func canSignFirm(job *firmJob, slot time.Time) bool {
	deadline, hasDeadline := job.ctx.Deadline()
	return job.ctx.Err() == nil && (!hasDeadline || slot.Before(deadline))
}

func hasLiveFirm(plans []firmPlan) bool {
	for _, plan := range plans {
		if plan.job.ctx.Err() == nil {
			return true
		}
	}
	return false
}
