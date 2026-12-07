package rfq

import (
	"context"
	"fmt"
	"math/big"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"
	"github.com/go-logr/logr"

	"github.com/symbioticfi/vault-solver/internal/chain"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
	liquidstrategies "github.com/symbioticfi/vault-solver/internal/liquidlane/strategies"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/settlementroute"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/strategies/types"
	"github.com/symbioticfi/vault-solver/internal/tokenpolicy"

	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/txmanager"
)

// txSender sends a transaction and blocks until the shared txmanager reports its typed outcome.
type txSender interface {
	Send(ctx context.Context, req txmanager.Request) txmanager.Result
}

// orderBackend is the backend order surface execution needs (satisfied by *backendClient).
type orderBackend interface {
	listOpenOrders(ctx context.Context, filler string, limit int) ([]backendOrder, error)
	getExecutableOrder(ctx context.Context, orderID, filler string) (*backendOrder, error)
	getOrder(ctx context.Context, orderID string) (*backendOrder, error)
	resolveDiscount(ctx context.Context, discountID string) (*resolveDiscountResponse, error)
	listDiscounts(ctx context.Context) (*discountsResponse, error)
}

// executable is the resolved, typed payload needed to build a fill (from the backend executable view).
type executable struct {
	quoteID        string
	encodedOrder   []byte
	signature      []byte
	deadline       int64
	filler         common.Address
	outputs        []backendOut
	maxSlippageBps *int64
	// pairInScope is passive proof from this attempt's already-read candidates.
	pairInScope bool
}

// executionService polls the backend for open orders and fills them via the Executor. The poll loop
// reserves each won order's liquidity and reconciles submitted ones; a single submitter sends fills
// in award order, because the shared nonce lane admits one at a time. Per-order work is guarded by an
// in-flight set so the two goroutines never handle the same order at once.
type executionService struct {
	chainID           int64
	tokenMetadata     *chain.Decimals
	executor          common.Address
	orderLimit        int
	maxNonceRetries   int
	pollInterval      time.Duration
	vaults            []recoveryVault
	whitelist         adapterWhitelist // nil disables adapter filtering
	tokenPolicy       tokenpolicy.Policy
	discountsEnabled  bool // false (external solver) skips the backend discounts API entirely
	backend           orderBackend
	store             *store
	reader            fillReader
	strategy          types.Strategy
	strategyName      string // registry key, reported as the strategy.name span attribute
	routing           settlementRouting
	simulateFill      func(context.Context, []byte) error
	txm               txSender
	metrics           *rfqMetrics
	orderPollObserver *observability.OperationObserver
	// links is shared with the server: it holds the span context of each quote this process served,
	// so a fill can link back to it (spec §12). nil disables linking.
	links *observability.SpanLinks
	log   logr.Logger
	now   func() time.Time

	inflightMu sync.Mutex
	inflight   map[string]bool
	// planningMu serializes the reservation snapshot, fresh reads and plan so two won orders
	// cannot both claim the same free capacity. Quotes read the ledger without it.
	planningMu sync.Mutex
	submitWake chan struct{}
	// sending is set while the submitter handles orders. The poll loop reserves won orders itself
	// only then; an idle submitter reserves them through its own plan on the wake that follows.
	sending atomic.Bool
}

// fillReader is the on-chain surface used to assemble fill-time strategy inputs.
type fillReader interface {
	readQuoteCandidates(
		ctx context.Context,
		inventory []solverInventory,
		tokenIn common.Address,
		tokenOut common.Address,
		amountIn *big.Int,
		pending pendingReservations,
		trace liquidstrategies.DecisionTrace,
	) ([]liquidlane.QuoteCandidate, error)
	latestBlock(ctx context.Context) (uint64, time.Time, error)
	readPermissionedVaultInventories(
		ctx context.Context, executor, tokenIn common.Address, vaults []recoveryVault, trace liquidstrategies.DecisionTrace,
	) (authorized []solverInventory, read int, err error)
	// resolveVaults returns the config entries with Vault/Asset resolved from the adapter at startup
	// (config carries only adapter addresses).
	resolveVaults(ctx context.Context, vaults []recoveryVault) ([]recoveryVault, error)
	setQuoteAdapters(resolved []recoveryVault)
	warmQuoteAdapters(ctx context.Context, adapters []common.Address) error
	validateDirectAuthorization(ctx context.Context, executor common.Address, vaults []recoveryVault) error
}

func (e *executionService) run(ctx context.Context) {
	submitterDone := make(chan struct{})
	go func() {
		defer close(submitterDone)
		e.submitLoop(ctx)
	}()
	defer func() { <-submitterDone }()
	e.syncOnce(ctx)
	t := time.NewTicker(e.pollInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			e.syncOnce(ctx)
		}
	}
}

// syncOnce polls open orders, reserves newly won ones and reconciles submitted ones, then wakes the
// submitter. It roots the fill trace for this cycle: the quote that produced an order lives in the
// backend's trace, not here. It never waits on a transaction.
func (e *executionService) syncOnce(ctx context.Context) {
	ctx, end := tracer.Start(ctx, "rfq.execution.sync")
	var err error
	defer func() { end(err) }()

	err = e.pollOpenOrders(ctx)
	switch {
	case err == nil:
	case observability.Canceled(ctx, err):
		observability.Log(ctx).V(1).Info("poll open orders", "error", err.Error())
	default:
		backendErrorLogger(observability.Log(ctx), err).Error(err, "poll open orders")
	}
	if ctx.Err() != nil {
		return // shutting down: reconciling with a dead context would only log a failure per order
	}
	for _, o := range e.store.activeOrders() {
		switch {
		case !o.Status.awaitsSubmission():
			e.handleOrder(ctx, o)
		case e.expireQueued(ctx, o):
		case e.sending.Load():
			e.reserveWon(ctx, o)
		}
	}
	e.store.sweep() // evict stale terminal orders so the maps stay bounded
	e.wakeSubmitter()
}

// submitLoop sends won orders oldest first, one pass per wake. A pass may block for a whole
// transaction lifecycle; polling and reservation continue meanwhile.
func (e *executionService) submitLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.submitWake:
		}
		e.sending.Store(true)
		for _, o := range e.store.ordersAwaitingSubmission() {
			if ctx.Err() != nil {
				e.sending.Store(false)
				return
			}
			e.handleOrder(ctx, o)
		}
		e.sending.Store(false)
	}
}

func (e *executionService) wakeSubmitter() {
	select {
	case e.submitWake <- struct{}{}:
	default:
	}
}

// expireUnsigned expires an order whose recorded deadline has passed while no transaction was signed
// for it. Retry preparation and uncertain nonce reconciliation expire locally at the recorded order
// deadline when backend views disappear; a nonce race itself is not proof of failed execution.
// Submitted/unknown inclusion keeps tracking.
// The caller owns the order through the in-flight set, so a fill in Send is never expired.
func (e *executionService) expireUnsigned(ctx context.Context, o *orderRecord) bool {
	unsignedRetry := o.Status == statusRetryWaiting || o.Status == statusNonceUncertain ||
		o.Status == statusQueued || o.Status == statusSubmitting || o.Status == statusNonceUsed || o.Status == statusEstimateReverted
	if !unsignedRetry || o.RetryDeadline.IsZero() || e.now().Before(o.RetryDeadline) {
		return false
	}
	if o.Status == statusEstimateReverted && o.EstimateKind == estimateRevertFatal {
		// The backend never established this order's business outcome. Preserve the known
		// simulation cause and report it once without claiming a failed fill.
		revert, cause, expired := e.store.expireFatalEstimate(o.OrderID)
		if expired {
			observability.Log(ctx).Error(errors.New(cause), "fatal fill estimate unresolved at order deadline",
				"revert", revert, "backendStatus", "unresolved")
		}
		return expired
	}
	e.markExpired(ctx, o.OrderID, common.Hash{}, deadlinePassed(o.RetryDeadline, e.now()))
	return true
}

// markExpired observes the bounded order outcome only once, when expiry follows retry exhaustion.
func (e *executionService) markExpired(ctx context.Context, orderID string, txHash common.Hash, reason string) {
	txHash, exhausted := e.store.markExpired(orderID, txHash, reason)
	observability.Decline(ctx, "fill_expired", reason)
	log := observability.Log(ctx)
	if txHash != (common.Hash{}) {
		log = log.WithValues("tx", txHash.Hex())
	}
	log.Info("order expired", "reason", reason)
	if exhausted {
		e.metrics.observeExpiredAfterNonceRetries()
	}
}

// deadlinePassed names an elapsed local order deadline and the time it was checked at.
func deadlinePassed(deadline, now time.Time) string {
	return "order deadline has passed: deadline " + formatTime(deadline) + " checked at " + formatTime(now)
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// expireQueued applies the deadline bound from the poll loop, so a queued order does not keep its
// reservation past its deadline while the submitter is busy with another fill. An order the
// submitter owns is left to it.
func (e *executionService) expireQueued(ctx context.Context, o *orderRecord) bool {
	if !e.acquire(o.OrderID) {
		return false
	}
	defer e.release(o.OrderID)
	if o = e.store.order(o.OrderID); o == nil || !o.Status.awaitsSubmission() {
		return false
	}
	ctx = observability.WithLogger(ctx, e.log.WithValues("orderId", o.OrderID, "quoteId", o.QuoteID))
	return e.expireUnsigned(ctx, o)
}

// reserveWon holds a won order's liquidity as soon as it is polled, before its turn on the
// transaction lane. It records no outcome: submission plans again and owns every failure.
func (e *executionService) reserveWon(ctx context.Context, o *orderRecord) {
	if e.store.reserved(o.OrderID) || e.isInflight(o.OrderID) {
		return
	}
	// Submission records every failure; these lines only explain why nothing was reserved yet.
	notReserved := func(reason string) {
		observability.Log(ctx).V(1).Info("won order not reserved yet; submission plans again",
			"orderId", o.OrderID, "quoteId", o.QuoteID, "reason", reason)
	}
	exec, err := e.resolveExecutable(ctx, o)
	if err != nil {
		notReserved("resolve executable order: " + err.Error())
		return
	}
	if exec == nil {
		notReserved("backend lists no open order for filler " + lowerAddr(e.executor))
		return
	}
	order, err := decodeOrder(exec.encodedOrder)
	if err != nil {
		notReserved("decode order: " + err.Error())
		return
	}
	outputToken, required, err := executableOrderTerms(exec, order, e.executor)
	if err != nil {
		notReserved("validate order: " + err.Error())
		return
	}
	chainObservedAt := e.now()
	// A failed header read still reserves: block zero subtracts every other order, and submission
	// records the deadline bound later.
	chainBlock, chainTime, err := e.reader.latestBlock(ctx)
	if err == nil {
		e.boundByOrderDeadline(o.OrderID, order, chainTime, chainObservedAt)
	}
	if _, err := e.buildFillPlan(ctx, o.OrderID, exec, order, outputToken, required, chainBlock); err != nil {
		notReserved("strategy fill plan: " + err.Error())
	}
}

func (e *executionService) pollOpenOrders(ctx context.Context) (err error) {
	ctx, end := tracer.Start(ctx, "rfq.execution.poll")
	defer func() { end(err) }()
	timer := observability.StartOperation(e.orderPollObserver)
	defer func() {
		outcome := observability.ExternalOperationSuccess
		if err != nil {
			outcome = observability.ExternalOperationError
		}
		timer.Finish(ctx, outcome)
	}()
	orders, err := e.backend.listOpenOrders(ctx, lowerAddr(e.executor), e.orderLimit)
	if err != nil {
		return err
	}
	for i := range orders {
		o := &orders[i]
		if e.store.upsertQueued(queuedOrder{OrderID: o.OrderID, QuoteID: o.QuoteID}) {
			e.metrics.observeWin()
			// Pair identity is available from the quote with this ID; never infer it from a fill.
			observability.Log(ctx).Info("quote awarded", "chainId", e.chainID,
				"orderId", o.OrderID, "quoteId", o.QuoteID)
		}
	}
	if len(orders) > 0 {
		observability.Log(ctx).V(1).Info("polled open orders", "count", len(orders))
	}
	if e.metrics != nil {
		e.metrics.observeOrderPoll(e.now())
	}
	return nil
}

func (e *executionService) handleOrder(ctx context.Context, o *orderRecord) {
	if !e.acquire(o.OrderID) {
		return
	}
	defer e.release(o.OrderID)
	// The caller's snapshot can predate a transaction the other goroutine just finished.
	if o = e.store.order(o.OrderID); o == nil {
		return
	}

	// The narrowed base logger, never a trace-stamped one: Log stamps each stage's own span.
	ctx = observability.WithLogger(ctx, e.log.WithValues("orderId", o.OrderID, "quoteId", o.QuoteID))
	ctx, end, _ := tracer.StartLinkedKey(ctx, e.links, o.QuoteID, "rfq.order",
		observability.AttrOrderID.String(o.OrderID),
		observability.AttrQuoteID.String(o.QuoteID),
	)
	defer end(nil) // each stage records its own failure; terminal skips are declined events here

	if o.Status.active() && !o.Status.awaitsSubmission() {
		// An indexed completion wins over local deadline expiry, including on the last poll.
		e.reconcileTerminalStatus(ctx, o.OrderID)
		if latest := e.store.order(o.OrderID); latest != nil {
			e.expireUnsigned(ctx, latest)
		}
		return
	}
	if e.expireUnsigned(ctx, o) {
		return
	}
	switch o.Status {
	case statusQueued, statusSubmitting:
		e.submitOrder(ctx, o.OrderID)
	case statusSubmitted, statusRetryWaiting, statusNonceUncertain, statusNonceUsed, statusEstimateReverted:
		// Backend observation is handled before local expiry above.
	case statusFilled, statusExpired, statusFailed, statusObsolete:
		// terminal — nothing to do
	}
}

func (e *executionService) submitOrder(ctx context.Context, orderID string) {
	e.store.markStatus(orderID, statusSubmitting, common.Hash{}, "")
	local := e.store.order(orderID)
	if local == nil {
		return
	}

	exec, err := e.resolveExecutable(ctx, local)
	if err != nil {
		backendErrorLogger(observability.Log(ctx), err).Error(err, "resolve executable order")
		return // transient; retried next cycle
	}
	if exec == nil {
		e.reconcileTerminalStatus(ctx, orderID)
		status := orderStatus("untracked")
		if latest := e.store.order(orderID); latest != nil {
			status = latest.Status
		}
		reason := "backend lists no open order for filler " + lowerAddr(e.executor) +
			"; local status after reconcile " + string(status)
		observability.Decline(ctx, "fill_skipped", reason)
		observability.Log(ctx).V(1).Info("fill skipped: order is no longer executable", "reason", reason)
		return
	}
	order, err := decodeOrder(exec.encodedOrder)
	if err != nil {
		e.fail(ctx, orderID, "decode order: "+err.Error())
		return
	}
	outputToken, required, err := executableOrderTerms(exec, order, e.executor)
	if err != nil {
		e.fail(ctx, orderID, "validate order: "+err.Error())
		return
	}
	chainObservedAt := e.now()
	chainBlock, chainTime, err := e.reader.latestBlock(ctx)
	if err != nil {
		observability.Log(ctx).Error(err, "read chain time")
		return
	}
	orderDeadline := time.Unix(order.Request.Deadline.Int64(), 0)
	if !orderDeadline.After(chainTime) {
		// Skip an already-expired order rather than spend gas on a fill the Reactor will revert.
		e.fail(ctx, orderID, "order deadline has passed: deadline "+formatTime(orderDeadline)+
			" is not after chain time "+formatTime(chainTime))
		return
	}
	e.boundByOrderDeadline(orderID, order, chainTime, chainObservedAt)

	selected, err := e.buildFillPlan(ctx, orderID, exec, order, outputToken, required, chainBlock)
	if err != nil {
		e.fail(ctx, orderID, "strategy fill plan: "+err.Error())
		return
	}
	traceAdapter(ctx, selected.Legs)

	fill, ok := e.buildFillCalldata(ctx, orderID, exec, order, selected, chainTime)
	if !ok {
		return
	}
	deadline := rfqFillDeadline(orderDeadline, fill.discountValidUntil)
	submissionDeadline, ok := liquidlane.SubmissionDeadline(deadline, chainTime, chainObservedAt, e.now())
	if !ok {
		source := "order deadline"
		if deadline.Before(orderDeadline) {
			source = "discount validUntil"
		}
		wallNow := e.now()
		e.fail(ctx, orderID, fmt.Sprintf(
			"fill execution deadline elapsed before submission: %s %s, chain time %s, wall time %s, planning took %s",
			source, formatTime(deadline), formatTime(chainTime), formatTime(wallNow), wallNow.Sub(chainObservedAt)))
		return
	}

	if !fill.routeValidUntil.IsZero() {
		if !e.now().Before(fill.routeValidUntil) {
			logConversionRetry(ctx, errors.Errorf("%s route expired at %s before submission", e.routing.Provider(), formatTime(fill.routeValidUntil)))
			return
		}
		if fill.routeValidUntil.Before(submissionDeadline) {
			submissionDeadline = fill.routeValidUntil
		}
	}

	var observeReceipt func(context.Context, txmanager.Result)
	if e.metrics != nil {
		var observePair func(context.Context, txmanager.Result)
		if exec.pairInScope {
			observePair = e.metrics.pairs.ReceiptObserver(e.chainID, order.Request.TokenIn, outputToken)
		}
		observeReceipt = e.metrics.fillAmounts.ReceiptObserver(observePair)
	}
	res, sendErr := e.sendFill(ctx, txmanager.Request{
		Solver: Name,
		To:     e.executor, Data: fill.calldata, Deadline: submissionDeadline, Label: "rfq-fill",
		Obsolete:       e.orderObsolete(orderID),
		ObserveReceipt: observeReceipt,
		RevertDecoder:  revertDecoder,
	})
	attemptHashes := append([]common.Hash{res.Hash}, res.Attempts...)
	attempt := e.store.recordAttempt(orderID, attemptHashes...)
	outcome := res.Outcome
	if !outcome.Included() && errors.Is(res.Err, txmanager.ErrRequestObsolete) {
		e.retireObsoleteOrder(ctx, orderID, res, res.Err)
		return
	}
	if !res.NotAdmitted && errors.Is(res.Err, txmanager.ErrFeeLimitReached) {
		// A ceiling stops this unsigned request, not the order's business execution. Retain
		// backend reconciliation and the ordinary polling/deadline bounds without a failure alert.
		observability.Decline(ctx, "fill_fee_limit", "transaction fee ceiling reached: "+errString(res.Err))
		e.store.markNonceUncertain(orderID, common.Hash{}, errString(res.Err), true)
		observability.Log(ctx).Info("fill fee ceiling reached; reconciling order", "attempt", attempt, "cause", errString(res.Err))
		e.reconcileTerminalStatus(ctx, orderID)
		return
	}
	kind, revertName := classifyEstimateRevert(res.Err)
	if kind == estimateRevertNonceUsed {
		observability.Decline(ctx, "fill_nonce_used", "Reactor order nonce is already used: "+errString(res.Err))
		e.store.markNonceUsed(orderID, errString(res.Err))
		observability.Log(ctx).Info("fill retired: Reactor order nonce already used", "attempt", attempt, "cause", errString(res.Err))
		return // Sending stops now; subsequent polling refines fill versus nonce invalidation.
	}
	if kind != estimateNotReverted {
		// Backend terminal evidence takes precedence over simulation: a sibling may have filled
		// this order. Setup errors stop; transient operations and undecoded races have a retry budget.
		observability.Decline(ctx, "fill_estimate_reverted", "fill estimate reverted with "+revertName+": "+errString(res.Err))
		e.store.markEstimateReverted(orderID, kind, revertName, errString(res.Err))
		observability.Log(ctx).Info("fill estimate reverted; reconciling order", "attempt", attempt, "revert", revertName,
			"cause", errString(res.Err))
		e.reconcileTerminalStatus(ctx, orderID)
		return
	}
	if outcome.NonceUncertain() || outcome == txmanager.OutcomeReverted {
		// A reverted transaction does not establish the business outcome: a sibling may have
		// filled it first. Backend evidence decides terminal state or a bounded, rebuilt retry.
		observability.Decline(ctx, "fill_nonce_uncertain", "transaction outcome "+string(outcome)+": "+errString(res.Err))
		e.store.markNonceUncertain(orderID, res.Hash, errString(res.Err), outcome == txmanager.OutcomeNonceConflict)
		observability.Log(ctx).Info("fill result requires order reconciliation", "attempt", attempt,
			"tx", res.Hash.Hex(), "outcome", outcome, "cause", errString(res.Err))
		e.reconcileTerminalStatus(ctx, orderID)
		return
	}
	if !outcome.Included() {
		if e.metrics != nil {
			fillOutcome := liquidlane.FillOutcomeFailure
			if res.NotAdmitted {
				fillOutcome = liquidlane.FillOutcomeNotAdmitted
			}
			e.metrics.fillAmounts.ObserveOutcome(fillOutcome)
		}
		status := statusFailed
		if outcome == txmanager.OutcomeTrackingStopped {
			// Inclusion is unknown; reconcile the backend without sending another transaction.
			status = statusSubmitted
		}
		e.store.markStatus(orderID, status, res.Hash, sendErr.Error())
		observability.Log(ctx).Error(sendErr, "fill failed", "attempt", attempt, "tx", res.Hash.Hex(),
			"outcome", outcome)
		return
	}
	if outcome == txmanager.OutcomeConfirmed {
		observability.Log(ctx).WithValues(e.tokenMetadata.PairLogFields(order.Request.TokenIn, outputToken)...).
			Info("filled order", "tx", res.Hash.Hex(), "chainId", e.chainID,
				"tokenIn", order.Request.TokenIn.Hex(), "tokenOut", outputToken.Hex(),
				"amountIn", order.Request.AmountIn.String(), "requiredAmountOut", required.String())
		if res.Receipt != nil && res.Receipt.BlockNumber != nil {
			e.store.markIncluded(orderID, res.Receipt.BlockNumber.Uint64())
		}
	} else {
		observability.Log(ctx).Error(res.Err, "fill included but confirmation wait failed",
			"attempt", attempt, "tx", res.Hash.Hex())
	}
	e.store.markStatus(orderID, statusSubmitted, res.Hash, "")
	e.reconcileTerminalStatus(ctx, orderID)
}

// orderObsolete returns the fill's Obsolete hook: the backend view of the order, the same source
// reconcileTerminalStatus reads. Once the backend reports a terminal status the fill can no longer
// succeed; an unknown status or a failed read keeps the pending fill alive.
func (e *executionService) orderObsolete(orderID string) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		bo, err := e.backend.getOrder(ctx, orderID)
		if err != nil {
			return false, errors.Errorf("get order %s: %w", orderID, err)
		}
		if bo == nil {
			return false, errors.Errorf("order %s not found", orderID)
		}
		terminal, known := backendOrderTerminal(bo.OrderStatus)
		if !known {
			return false, errors.Errorf("order %s: %w %q", orderID, errUnknownOrderStatus, bo.OrderStatus)
		}
		return terminal, nil
	}
}

// backendOrderTerminal classifies a backend order status: open orders can still be filled, and every
// other known status is final. known is false for a status this solver does not recognize.
func backendOrderTerminal(status string) (terminal, known bool) {
	switch status {
	case backendOrderStatusOpen:
		return false, true
	case "filled", "expired", "error", "cancelled", "unverified", "insufficient-funds":
		return true, true
	default:
		return false, false
	}
}

// retireObsoleteOrder ends an order the backend reports as no longer fillable: it was filled,
// possibly by an earlier fill of ours whose inclusion was unknown, cancelled, expired, or failed.
// Retrying cannot succeed, so the order becomes terminal and the backend's status is recorded.
func (e *executionService) retireObsoleteOrder(
	ctx context.Context, orderID string, res txmanager.Result, sendErr error,
) {
	// An owned attempt may still produce a normal or late success receipt, including an
	// earlier request whose unsigned retry is obsolete. Only unsigned orders count as skips.
	local := e.store.order(orderID)
	if e.metrics != nil && local != nil && len(local.AttemptHashes) == 0 {
		e.metrics.fillAmounts.ObserveOutcome(liquidlane.FillOutcomeObsolete)
	}
	observability.Decline(ctx, "fill_obsolete", sendErr.Error())
	observability.Log(ctx).Info("fill skipped: order no longer fillable",
		"tx", res.Hash.Hex(), "outcome", res.Outcome, "cause", sendErr.Error())
	e.store.markStatus(orderID, statusObsolete, res.Hash, sendErr.Error())
	e.reconcileTerminalStatus(ctx, orderID)
}

// boundByOrderDeadline records the order's chain deadline as the local bound on unsigned work, so a
// won order the backend stops reporting cannot hold its reservation past the point a fill could land.
func (e *executionService) boundByOrderDeadline(
	orderID string, order executor.IReactorOrder, chainTime, chainObservedAt time.Time,
) {
	orderDeadline := time.Unix(order.Request.Deadline.Int64(), 0)
	if deadline, ok := liquidlane.SubmissionDeadline(orderDeadline, chainTime, chainObservedAt, e.now()); ok {
		e.store.boundUnsignedWork(orderID, deadline)
	}
}

type fillCalldata struct {
	calldata           []byte
	discountValidUntil time.Time
	routeValidUntil    time.Time
}

// buildFillCalldata resolves the plan's discount legs and encodes the Executor fill. It reports
// whether submission may proceed, having already recorded the order outcome when it may not.
func (e *executionService) buildFillCalldata(
	ctx context.Context,
	orderID string,
	exec *executable,
	order executor.IReactorOrder,
	selected *fillPlan,
	chainTime time.Time,
) (fillCalldata, bool) {
	// buildCtx is the stage; ctx stays the order span, so a terminal skip is declined there rather
	// than on a stage span this function has already ended.
	buildCtx, end := tracer.Start(ctx, "rfq.order.build")
	var err error
	defer func() { end(err) }()

	swaps := directSwaps(selected, order.Request.TokenIn, e.executor)
	discountSwaps, discountValidUntil, err := e.buildDiscountSwapInputs(buildCtx, selected, chainTime)
	if err != nil {
		// The backend swapping the adapter under a quoted leg must never be filled as-is: fail the
		// order instead of submitting. While the backend still lists the order open, the next poll
		// re-arms it and re-resolves the discount, so a transient mis-resolution self-heals without
		// ever sending a tx through the wrong adapter (mirrors the TS filler's lifecycle).
		if errors.Is(err, errDiscountAdapterMismatch) || errors.Is(err, errDiscountsDisabled) {
			e.fail(ctx, orderID, err.Error())
			err = nil // failing closed on a backend-side swap is an expected skip, not a stage error
			return fillCalldata{}, false
		}
		// A discount resolve is a live backend call; treat its failure as transient (leave the order
		// in submitting and retry next cycle) rather than terminal. Once the order is no longer open
		// the executable lookup returns nil and reconciliation marks it expired/filled.
		backendErrorLogger(observability.Log(ctx), err).Error(err, "resolve discounts (will retry)")
		return fillCalldata{}, false
	}
	encode := func(calls []executorCall) ([]byte, error) {
		return encodeFill(order, exec.signature, swaps, discountSwaps, calls...)
	}
	var calldata []byte
	var routeValidUntil time.Time
	if settlement, composed := settlementToken(e.routing, order.Request.TokenIn, order.Outputs[0].Token); composed {
		calldata, routeValidUntil, err = e.fillConversion(buildCtx, order, selected, settlement, exec.maxSlippageBps, encode)
		if err != nil {
			logConversionRetry(ctx, err)
			err = nil // a fresh route can still satisfy the signed terms on a later poll
			return fillCalldata{}, false
		}
	} else if calldata, err = encode(nil); err != nil {
		e.fail(ctx, orderID, "encode fill: "+err.Error())
		return fillCalldata{}, false
	}

	return fillCalldata{calldata: calldata, discountValidUntil: discountValidUntil, routeValidUntil: routeValidUntil}, true
}

// sendFill submits the fill as the rfq.order.submit stage and reports the transaction on both that
// stage and the order span it belongs to. The returned error is the failure the outcome carries,
// synthesized when the manager reports a non-inclusive outcome without one.
func (e *executionService) sendFill(
	ctx context.Context, req txmanager.Request,
) (res txmanager.Result, err error) {
	submitCtx, end := tracer.Start(ctx, "rfq.order.submit")
	defer func() { end(err) }()

	res = e.txm.Send(submitCtx, req)
	txmanager.RecordResult(submitCtx, res) // the stage
	txmanager.RecordResult(ctx, res)       // the order span it belongs to
	if !res.Outcome.Included() && errors.Is(res.Err, txmanager.ErrRequestObsolete) {
		observability.Decline(submitCtx, "fill_obsolete", res.Err.Error())
		return res, nil
	}
	if res.Outcome.NonceUncertain() || res.Outcome == txmanager.OutcomeReverted {
		observability.Decline(submitCtx, "fill_nonce_uncertain", "transaction outcome "+string(res.Outcome)+": "+errString(res.Err))
		return res, nil
	}
	if !res.NotAdmitted && errors.Is(res.Err, txmanager.ErrFeeLimitReached) {
		observability.Decline(submitCtx, "fill_fee_limit", "transaction fee ceiling reached: "+errString(res.Err))
		return res, nil
	}
	if kind, revert := classifyEstimateRevert(res.Err); kind != estimateNotReverted {
		observability.Decline(submitCtx, "fill_estimate_reverted", "fill estimate reverted with "+revert+": "+errString(res.Err))
		return res, nil
	}
	err = res.Err // included-but-unconfirmed still carries the wait failure
	if err == nil && !res.Outcome.Included() {
		err = errors.Errorf("unknown transaction outcome %q", res.Outcome)
	}
	return res, err
}

// resolveExecutable returns the executable payload for a polled order from the backend.
func (e *executionService) resolveExecutable(ctx context.Context, local *orderRecord) (exec *executable, err error) {
	ctx, end := tracer.Start(ctx, "rfq.order.resolve")
	defer func() { end(err) }()

	bo, err := e.backend.getExecutableOrder(ctx, local.OrderID, lowerAddr(e.executor))
	if err != nil {
		return nil, err
	}
	if bo == nil {
		return nil, nil
	}
	return executableFromBackend(bo)
}

func (e *executionService) reconcileTerminalStatus(ctx context.Context, orderID string) {
	ctx, end := tracer.Start(ctx, "rfq.order.report")
	var err error
	defer func() { end(err) }()

	var bo *backendOrder
	bo, err = e.backend.getOrder(ctx, orderID)
	if err != nil {
		backendErrorLogger(observability.Log(ctx), err).Error(err, "reconcile: get order")
		return
	}
	if bo == nil {
		observability.Log(ctx).V(1).Info("reconcile: backend has no record of order; retaining local status")
		return
	}
	txHash := common.Hash{}
	// HexToHash silently zero-pads/truncates malformed input, so only accept a well-formed 32-byte
	// hash from the backend; otherwise leave it zero rather than record a garbage reference.
	if bo.TxHash != nil && isHash32(*bo.TxHash) {
		txHash = common.HexToHash(*bo.TxHash)
	}
	switch bo.OrderStatus {
	case "filled":
		if e.store.markFilled(orderID, txHash) {
			observability.Log(ctx).Info("order filled by peer", "tx", txHash.Hex())
			if e.metrics != nil {
				e.metrics.fillAmounts.ObserveOutcome(fillOutcomePeer)
			}
		}
	case "expired":
		e.markExpired(ctx, orderID, txHash, "backend status expired")
	case backendOrderStatusOpen:
		local := e.store.order(orderID)
		if local == nil || ctx.Err() != nil {
			return
		}
		if local.Status == statusEstimateReverted {
			err = e.reconcileEstimateRevert(ctx, local)
			return
		}
		if local.Status != statusNonceUncertain {
			return
		}
		exhausted := local.NonceRetryExhausted || (!local.NonceConflict && local.NonceRetries >= e.maxNonceRetries)
		if exhausted && e.store.markNonceRetryExhausted(orderID) {
			e.metrics.observeNonceRetryExhausted()
			observability.Log(ctx).Info("nonce retry budget exhausted; observing backend until order deadline",
				"retries", local.NonceRetries, "deadline", local.RetryDeadline)
		}
		now := e.now()
		if local.RetryDeadline.IsZero() || !now.Before(local.RetryDeadline) {
			e.markExpired(ctx, orderID, local.TxHash, deadlinePassed(local.RetryDeadline, now))
			return
		}
		retryAt := now.Add(e.pollInterval)
		if exhausted || !retryAt.Before(local.RetryDeadline) {
			// A retry needs room for another poll, but settlement remains observable until the
			// actual deadline. In particular, a sibling fill may only reach the backend then.
			if !exhausted {
				observability.Log(ctx).V(1).Info("nonce retry skipped: next poll is not before the order deadline; observing backend",
					"retryAt", retryAt, "deadline", local.RetryDeadline)
			}
			return
		}
		if e.store.scheduleNonceRetry(orderID, e.maxNonceRetries, retryAt,
			local.RetryDeadline, local.TxHash, local.LastError) {
			observability.Log(ctx).V(1).Info("order remains open after uncertain nonce result; fresh retry scheduled",
				"retryAt", retryAt, "tx", local.TxHash.Hex())
		}
	case "error", "cancelled", "unverified", "insufficient-funds":
		reason := "backend terminal status " + bo.OrderStatus
		observability.Decline(ctx, "fill_failed", reason)
		status := statusFailed
		if local := e.store.order(orderID); local != nil && local.TxHash == (common.Hash{}) {
			// Unsigned preparation failures can be re-armed; a terminal backend decision cannot.
			status = statusObsolete
		}
		observability.Log(ctx).Info("order failed", "reason", reason, "status", status, "tx", txHash.Hex())
		e.store.markStatus(orderID, status, txHash, reason)
	default:
		// The client tolerates a dropped or renamed field, so "" or a new value reaches here. Marking
		// it failed would re-arm the order and re-submit a fill the backend may still consider live.
		err = errUnknownOrderStatus
		observability.Log(ctx).Error(err, "reconcile: retaining order", "status", bo.OrderStatus)
	}
}

var errUnknownOrderStatus = errors.New("unrecognized backend order status")

// buildFillPlan gives the trusted strategy the awarded order terms plus current solver inputs, then
// replaces the order's reservation with the plan. The strategy owns route economics; the solver
// assembles the fresh snapshot, subtracts every other won order and enforces solver-owned structural
// constraints on the returned plan.
func (e *executionService) buildFillPlan(
	ctx context.Context,
	orderID string,
	exec *executable,
	order executor.IReactorOrder,
	outputToken common.Address,
	required *big.Int,
	snapshotBlock uint64,
) (plan *fillPlan, err error) {
	ctx, end := tracer.Start(ctx, "rfq.order.plan", observability.AttrStrategy.String(e.strategyName))
	defer func() { end(err) }()
	e.planningMu.Lock()
	defer e.planningMu.Unlock()
	exec.pairInScope = false
	pending := func(inventory []solverInventory) liquidlane.CapacityReservations {
		return e.store.pendingReservations(orderID, inventory)
	}

	summary := fillInventorySummary{vaults: len(e.vaults), drops: newInventoryDrops(ctx)}
	// Direct inventories are filtered to adapters this executor is authorized to fill through. Skipped
	// when no candidate vaults are configured (a discount-only solver), leaving discount legs only.
	inv := make([]solverInventory, 0, len(e.vaults)+1)
	if len(e.vaults) > 0 {
		direct, read, derr := e.reader.readPermissionedVaultInventories(ctx, e.executor, order.Request.TokenIn, e.vaults, summary.drops.trace)
		if derr != nil {
			return nil, derr
		}
		summary.directRead, summary.directAuthorized = read, len(direct)
		// Read after the header, so the state reflects at least snapshotBlock.
		for index := range direct {
			direct[index].BlockNumber = snapshotBlock
		}
		inv = append(inv, direct...)
	}
	// Discount inventories use the internal-only discounts API; external solvers skip it (adapters alone).
	if e.discountsEnabled {
		var discounted []solverInventory
		discounted, summary.discountsErr = e.discountInventories(ctx, order.Request.TokenIn, inv, summary.drops.trace)
		summary.discounts = len(discounted)
		inv = append(inv, discounted...)
	}
	summary.inventory = len(inv)
	settlement, composed := settlementToken(e.routing, order.Request.TokenIn, outputToken)
	req := strategyRequest{
		RequestID: exec.quoteID, QuoteID: exec.quoteID,
		TokenIn: order.Request.TokenIn, TokenOut: settlement, Amount: order.Request.AmountIn,
	}
	requireSingleRoute := e.tokenPolicy.RequiresSingleRoute(req.TokenIn)
	var candidates []liquidlane.QuoteCandidate
	if len(inv) > 0 {
		candidates, err = e.reader.readQuoteCandidates(ctx, inv, req.TokenIn, req.TokenOut, req.Amount, pending, summary.drops.trace)
		if err != nil {
			return nil, errors.Errorf("fill: read LiquidLane candidates: %w", err)
		}
	}
	summary.candidates = len(candidates)
	award := req
	award.TokenOut = outputToken
	exec.pairInScope = e.observeAwardPair(ctx, orderID, award, required, candidates)
	if composed {
		required = nil // the signed amount is denominated in the final asset
	}
	input := newFillInput(e.chainID, e.executor, req, candidates, required, requireSingleRoute, e.now())
	input.RequireFullCoverage = composed
	plan, err = e.strategy.BuildFillPlan(ctx, input)
	if err == nil && plan == nil {
		err = errors.New("strategy returned no plan and no reason")
	}
	if err != nil {
		return nil, errors.Errorf("%w (%s)", err, summary)
	}
	if verr := validateSingleRoute(input.RequireSingleRoute, len(plan.Legs)); verr != nil {
		return nil, errors.Errorf("fill: strategy: %w", verr)
	}
	reservations, err := fillPlanReservations(plan, candidates)
	if err != nil {
		return nil, err
	}
	if err := e.store.reserve(orderID, reservations); err != nil {
		return nil, errors.Errorf("fill: reserve capacity: %w", err)
	}
	return plan, nil
}

// observeAwardPair enriches an existing backend assignment only after the normal planning path
// validated its executable terms and obtained current candidates. It performs no reads or sends and
// does not imply strategy acceptance or a fill. Order identity survives missing quote-log history.
func (e *executionService) observeAwardPair(ctx context.Context, orderID string, req strategyRequest, required *big.Int, candidates []liquidlane.QuoteCandidate) bool {
	if e.chainID <= 0 || req.TokenIn == (common.Address{}) || req.TokenOut == (common.Address{}) || req.TokenIn == req.TokenOut ||
		req.Amount == nil || req.Amount.Sign() <= 0 || required == nil || required.Sign() <= 0 || !e.tokenPolicy.Allows(req.TokenIn) {
		return false
	}
	settlement, composed := settlementToken(e.routing, req.TokenIn, req.TokenOut)
	var route *liquidlane.Route
	for i := range candidates {
		candidate := &candidates[i].Route
		if candidate.TokenIn != req.TokenIn || candidate.TokenOut != settlement ||
			candidate.ID != liquidlane.NewRouteID(e.chainID, candidate.Adapter, req.TokenIn, settlement) {
			continue
		}
		if route != nil && (route.TokenInDecimals != candidate.TokenInDecimals || route.TokenOutDecimals != candidate.TokenOutDecimals) {
			return false
		}
		route = candidate
	}
	if route == nil {
		return false
	}
	assignedAt, first := e.store.markAwardPairObserved(orderID)
	if !first {
		return true
	}
	if e.metrics != nil {
		e.metrics.pairs.Assignment(e.chainID, req.TokenIn, req.TokenOut, "observed")
	}
	// Keep optional cached symbols, but use only current validated candidate decimals for units.
	var metadata []any
	fields := e.tokenMetadata.PairLogFields(req.TokenIn, req.TokenOut)
	for i := 0; i < len(fields); i += 2 {
		if fields[i] != "tokenInDecimals" && (composed || fields[i] != "tokenOutDecimals") {
			metadata = append(metadata, fields[i], fields[i+1])
		}
	}
	if route.TokenInDecimals >= 0 && route.TokenInDecimals <= 255 {
		metadata = append(metadata, "tokenInDecimals", route.TokenInDecimals)
	}
	if !composed && route.TokenOutDecimals >= 0 && route.TokenOutDecimals <= 255 {
		metadata = append(metadata, "tokenOutDecimals", route.TokenOutDecimals)
	}
	observability.Log(ctx).WithValues(metadata...).Info("quote award pair verified",
		"chainId", e.chainID, "orderId", orderID, "quoteId", req.QuoteID, "assignmentObservedAt", assignedAt.UnixMilli(),
		"tokenIn", req.TokenIn.Hex(), "tokenOut", req.TokenOut.Hex(),
		"amountIn", req.Amount.String(), "requiredAmountOut", required.String(),
		"pairInScope", true, "pairScope", "directed_route", "pairScopeSource", "validated_candidates")
	return true
}

// buildDiscountSwapInputs resolves each discount leg's fresh signed discount from the backend and
// encodes it into the Executor's DiscountSwapInput. Direct-only strategies return nil.
func (e *executionService) buildDiscountSwapInputs(
	ctx context.Context,
	selected *fillPlan,
	chainTime time.Time,
) ([]executor.IReactorDiscountSwapInput, time.Time, error) {
	var out []executor.IReactorDiscountSwapInput
	var validUntil time.Time
	for _, leg := range selected.Legs {
		if leg.DiscountID == nil {
			continue
		}
		// Defensive: external solvers never produce discount legs; fail closed (see errDiscountsDisabled).
		if !e.discountsEnabled {
			return nil, time.Time{}, errors.Errorf("%w: leg %s", errDiscountsDisabled, leg.DiscountID.Hex())
		}
		resolved, err := e.backend.resolveDiscount(ctx, leg.DiscountID.Hex())
		if err != nil {
			return nil, time.Time{}, errors.Errorf("resolve discount %s: %w", leg.DiscountID.Hex(), err)
		}
		parsed, err := discounts.ParseSigned(resolved)
		if err != nil {
			return nil, time.Time{}, errors.Errorf("discount: %w", err)
		}
		if parsed.Adapter != leg.Adapter {
			return nil, time.Time{}, errors.Errorf(
				"%w: resolved %s, leg %s", errDiscountAdapterMismatch, parsed.Adapter.Hex(), leg.Adapter.Hex(),
			)
		}
		if err := discounts.ValidateSelection(parsed, discounts.Selection{
			DiscountID: *leg.DiscountID,
			Adapter:    leg.Adapter, TokenIn: selected.TokenIn,
		}, chainTime); err != nil {
			return nil, time.Time{}, errors.Errorf("discount: %w", err)
		}
		dsi, err := toDiscountSwapInput(parsed, leg, e.executor)
		if err != nil {
			return nil, time.Time{}, err
		}
		out = append(out, dsi)
		deadline := discounts.ValidUntil(parsed)
		if validUntil.IsZero() || deadline.Before(validUntil) {
			validUntil = deadline
		}
	}
	return out, validUntil, nil
}

func rfqFillDeadline(orderDeadline, discountValidUntil time.Time) time.Time {
	if !discountValidUntil.IsZero() && discountValidUntil.Before(orderDeadline) {
		return discountValidUntil
	}
	return orderDeadline
}

// discountInventories fetches offered discounts and turns those redeemable
// against tokenIn into discount-leg candidates: keep discounts whose adapter is whitelisted, whose
// tokenToRedeem == tokenIn, and whose adapter is not already permissioned. Solver-side candidate
// normalization later filters collateral to the order's tokenOut. Each dropped offer is declined on
// trace; a list failure is logged and returned so the fill can proceed on direct inventory alone.
func (e *executionService) discountInventories(
	ctx context.Context, tokenIn common.Address, direct []solverInventory, trace liquidstrategies.DecisionTrace,
) ([]solverInventory, error) {
	resp, err := e.backend.listDiscounts(ctx)
	if err != nil {
		backendErrorLogger(observability.Log(ctx), err).Error(err, "fill: list discounts")
		return nil, err
	}
	seen := make(map[common.Address]bool, len(direct))
	for _, d := range direct {
		seen[d.Adapter] = true
	}
	if resp == nil {
		return nil, nil
	}
	now := e.now().Unix()
	var out []solverInventory
	for _, listing := range resp.Discounts {
		offer, err := discounts.ParseOffer(listing)
		if err != nil {
			trace.Decline("inventory", "discount offer is invalid", "discountId", listing.DiscountID, "error", err.Error())
			continue
		}
		adapter := offer.Adapter
		switch {
		case offer.Deadline <= now:
			trace.Decline("inventory", "discount offer expired", "discountId", offer.DiscountID,
				"deadline", offer.Deadline, "now", now)
			continue
		case offer.TokenToRedeem != tokenIn:
			trace.Decline("inventory", "discount tokenToRedeem is not the order tokenIn", "discountId", offer.DiscountID,
				"tokenToRedeem", offer.TokenToRedeem, "tokenIn", tokenIn)
			continue
		case !e.whitelist.allows(adapter):
			trace.Decline("inventory", "discount adapter is not whitelisted", "discountId", offer.DiscountID, "adapter", adapter)
			continue
		case seen[adapter]:
			trace.Decline("inventory", "discount adapter is already a direct inventory", "discountId", offer.DiscountID, "adapter", adapter)
			continue
		}
		route := liquidlane.NewRoute(
			e.chainID, adapter, common.Address{}, tokenIn, offer.Collateral, 0, offer.CollateralDecimals,
		)
		// The discounts API does not expose the backing vault. Keep unknown adapters in independent
		// capacity domains instead of making address(0) look like one shared vault.
		route.CapacityID = liquidlane.CapacityID(route.ID)
		item := liquidlane.DiscountInventory(
			route, offer.MaxAssets, nil, offer.DiscountID, time.Unix(offer.Deadline, 0),
		)
		item.Discount = liquidlane.CloneBig(offer.Discount)
		item.BlockNumber = offer.BlockNumber
		out = append(out, item)
	}
	return out, nil
}

// errDiscountAdapterMismatch marks a backend-resolved discount whose adapter differs from the
// strategy leg it was quoted for. The leg's adapter was whitelist-filtered at selection time, so a
// mismatch means the backend swapped the adapter under us — never fill through it.
var errDiscountAdapterMismatch = errors.New("resolved discount adapter does not match the strategy leg adapter")

// errDiscountsDisabled marks a discount leg seen while discounts are off (external solver). Terminal —
// fail the order, no tx. Defensive: the external profile never advertises discount candidates.
var errDiscountsDisabled = errors.New("discount leg present but discounts are disabled")

// toDiscountSwapInput converts a resolved signed discount + its strategy leg into the Executor input.
func toDiscountSwapInput(
	parsed *discounts.Signed, leg fillLeg, recipient common.Address,
) (executor.IReactorDiscountSwapInput, error) {
	if parsed == nil {
		return executor.IReactorDiscountSwapInput{}, errors.New("discount: resolved discount is nil")
	}
	// Mirrors buildDiscountSwapInputs in discounts.ts: the outer adapter comes from the resolved
	// discount's adapter, the inner Discount no longer carries the vault field, and the input drops
	// amountOut.
	return executor.IReactorDiscountSwapInput{
		Adapter: parsed.Adapter,
		DiscountSwap: executor.ILiquidLaneAdapterDiscountSwap{
			Discount: executor.ILiquidLaneAdapterDiscount{
				TokenToRedeem: parsed.Terms.TokenToRedeem,
				Discount:      parsed.Terms.Discount, Signer: parsed.Terms.Signer, Protocol: parsed.Terms.Protocol,
				Nonce: parsed.Terms.Nonce, Deadline: parsed.Terms.Deadline,
			},
			SignerSignature:  parsed.SignerSignature,
			ProtocolDeadline: parsed.ProtocolDeadline,
		},
		ProtocolSignature: parsed.ProtocolSignature,
		Recipient:         recipient,
		AmountIn:          new(big.Int).Set(leg.AmountIn),
	}, nil
}

// fail records a terminal skip: expected, so it declines the span rather than erroring it, the same
// way it logs at Info rather than Error.
func (e *executionService) fail(ctx context.Context, orderID, msg string) {
	observability.Decline(ctx, "fill_failed", msg)
	observability.Log(ctx).Info("order failed", "reason", msg)
	e.store.markStatus(orderID, statusFailed, common.Hash{}, msg)
}

func errString(err error) string {
	if err == nil {
		return "not available"
	}
	return err.Error()
}

func (e *executionService) acquire(orderID string) bool {
	e.inflightMu.Lock()
	defer e.inflightMu.Unlock()
	if e.inflight[orderID] {
		return false
	}
	e.inflight[orderID] = true
	return true
}

func (e *executionService) release(orderID string) {
	e.inflightMu.Lock()
	defer e.inflightMu.Unlock()
	delete(e.inflight, orderID)
}

func (e *executionService) isInflight(orderID string) bool {
	e.inflightMu.Lock()
	defer e.inflightMu.Unlock()
	return e.inflight[orderID]
}

/* ───────── executable helpers ───────── */

func executableFromBackend(bo *backendOrder) (*executable, error) {
	if bo.EncodedOrder == nil || bo.ProtocolSignature == nil || bo.Deadline == nil || bo.Filler == nil {
		return nil, errors.Errorf("executable order payload incomplete: encodedOrder=%t protocolSignature=%t deadline=%t filler=%t",
			bo.EncodedOrder != nil, bo.ProtocolSignature != nil, bo.Deadline != nil, bo.Filler != nil)
	}
	if err := settlementroute.ValidateMaxSlippageBps(bo.MaxSlippageBps); err != nil {
		return nil, errors.Errorf("executable order: %w", err)
	}
	if !common.IsHexAddress(*bo.Filler) {
		return nil, errors.Errorf("invalid filler %q", *bo.Filler)
	}
	encoded, err := hexutil.Decode(*bo.EncodedOrder)
	if err != nil {
		return nil, errors.Errorf("decode encodedOrder: %w", err)
	}
	sig, err := hexutil.Decode(*bo.ProtocolSignature)
	if err != nil {
		return nil, errors.Errorf("decode protocolSignature: %w", err)
	}
	return &executable{
		quoteID:        bo.QuoteID,
		encodedOrder:   encoded,
		signature:      sig,
		deadline:       *bo.Deadline,
		filler:         common.HexToAddress(*bo.Filler),
		outputs:        bo.Outputs,
		maxSlippageBps: bo.MaxSlippageBps,
	}, nil
}

// isHash32 reports whether s is a 0x-prefixed, well-formed 32-byte hash.
func isHash32(s string) bool {
	b, err := hexutil.Decode(s)
	return err == nil && len(b) == 32
}

func executableOrderTerms(
	exec *executable,
	order executor.IReactorOrder,
	expectedFiller common.Address,
) (common.Address, *big.Int, error) {
	if order.Filler != expectedFiller {
		return common.Address{}, nil, errors.Errorf("signed order assigns filler %s, not executor %s",
			order.Filler.Hex(), expectedFiller.Hex())
	}
	if exec.filler != order.Filler {
		return common.Address{}, nil, errors.Errorf("backend filler %s does not match signed order filler %s",
			exec.filler.Hex(), order.Filler.Hex())
	}
	if order.Request.TokenIn == (common.Address{}) || order.Request.AmountIn == nil || order.Request.AmountIn.Sign() <= 0 {
		return common.Address{}, nil, errors.Errorf("signed order has invalid input: tokenIn %s amountIn %v",
			order.Request.TokenIn.Hex(), order.Request.AmountIn)
	}
	if order.Request.Deadline == nil || !order.Request.Deadline.IsInt64() ||
		order.Request.Deadline.Sign() <= 0 {
		return common.Address{}, nil, errors.Errorf("signed order has invalid deadline %v", order.Request.Deadline)
	}
	if exec.deadline != order.Request.Deadline.Int64() {
		return common.Address{}, nil, errors.Errorf("backend deadline %d does not match signed order deadline %s",
			exec.deadline, order.Request.Deadline)
	}
	token, ok := singleOrderOutputToken(order.Outputs)
	if !ok {
		return common.Address{}, nil, errors.Errorf(
			"only single output-token orders are supported: %d outputs need one shared non-zero token", len(order.Outputs))
	}
	required, err := sumOrderOutputs(order.Outputs)
	if err != nil {
		return common.Address{}, nil, err
	}
	if err := matchBackendOutputs(exec.outputs, order.Outputs); err != nil {
		return common.Address{}, nil, err
	}
	return token, required, nil
}

func singleOrderOutputToken(outputs []executor.IReactorOutput) (common.Address, bool) {
	if len(outputs) == 0 {
		return common.Address{}, false
	}
	token := outputs[0].Token
	for _, o := range outputs {
		if o.Token != token {
			return common.Address{}, false
		}
	}
	if token == (common.Address{}) {
		return common.Address{}, false
	}
	return token, true
}

func sumOrderOutputs(outputs []executor.IReactorOutput) (*big.Int, error) {
	total := new(big.Int)
	for i, output := range outputs {
		if output.Amount == nil || output.Amount.Sign() <= 0 {
			return nil, errors.Errorf("signed order output %d has invalid amount %v", i, output.Amount)
		}
		if output.Recipient == (common.Address{}) {
			return nil, errors.Errorf("signed order output %d has invalid recipient", i)
		}
		total.Add(total, output.Amount)
	}
	return total, nil
}

func matchBackendOutputs(backend []backendOut, signed []executor.IReactorOutput) error {
	if len(backend) != len(signed) {
		return errors.Errorf("backend outputs do not match signed order: %d backend outputs, %d signed", len(backend), len(signed))
	}
	for i, output := range backend {
		if !common.IsHexAddress(output.Token) || !common.IsHexAddress(output.Recipient) {
			return errors.Errorf("backend output %d has invalid address: token %q recipient %q", i, output.Token, output.Recipient)
		}
		amount, ok := new(big.Int).SetString(output.Amount, 10)
		if !ok || amount.Sign() <= 0 {
			return errors.Errorf("backend output %d has invalid amount %q", i, output.Amount)
		}
		if common.HexToAddress(output.Token) != signed[i].Token ||
			common.HexToAddress(output.Recipient) != signed[i].Recipient ||
			amount.Cmp(signed[i].Amount) != 0 {
			return errors.Errorf("backend output %d (token %s, recipient %s, amount %s) does not match signed order (%s, %s, %s)",
				i, output.Token, output.Recipient, amount, signed[i].Token.Hex(), signed[i].Recipient.Hex(), signed[i].Amount)
		}
	}
	return nil
}
