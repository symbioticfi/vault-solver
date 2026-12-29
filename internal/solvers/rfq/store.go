package rfq

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/parse"
)

// orderStatus is the local order lifecycle. Abandonment and uncertain nonce outcomes
// can enter retry_waiting before a fresh open-order poll re-arms them; other signed failures are terminal.
type orderStatus string

const (
	statusQueued       orderStatus = "queued"
	statusSubmitting   orderStatus = "submitting"
	statusSubmitted    orderStatus = "submitted"
	statusFilled       orderStatus = "filled"
	statusExpired      orderStatus = "expired"
	statusFailed       orderStatus = "failed"
	statusRetryWaiting orderStatus = "retry_waiting"
	// A nonce race does not prove our fill landed. Reconcile the backend before fresh retry.
	statusNonceUncertain orderStatus = "nonce_uncertain"
	// The Reactor consumed/inactivated the order nonce. Sending is retired immediately;
	// backend observation only refines fill versus invalidation until the order deadline.
	statusNonceUsed orderStatus = "nonce_used"
	// An unsigned estimate is reconciled before protocol errors or a bounded retry are chosen.
	statusEstimateReverted orderStatus = "estimate_reverted"
	// statusObsolete is terminal: the backend reported the order no longer fillable while our fill was
	// being sent, so it is never re-armed, even if a stale open-order listing still returns it.
	statusObsolete orderStatus = "obsolete"
)

func (s orderStatus) active() bool {
	return s == statusQueued || s == statusSubmitting || s == statusSubmitted ||
		s == statusRetryWaiting || s == statusNonceUncertain || s == statusNonceUsed || s == statusEstimateReverted
}

// awaitsSubmission reports a won order the submitter still has to send.
func (s orderStatus) awaitsSubmission() bool {
	return s == statusQueued || s == statusSubmitting
}

const (
	// terminalOrderTTL is how long terminal orders (and their attempt counts) are retained for
	// reconciliation/observability before eviction.
	terminalOrderTTL = 3 * time.Hour
)

// orderRecord is the local tracking state for one order. The executable payload is fetched fresh
// from the backend at fill time; only a translated deadline is retained to bound unsigned retries.
type orderRecord struct {
	OrderID      string
	QuoteID      string
	Status       orderStatus
	TxHash       common.Hash
	LastError    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	NonceRetries int
	// NonceRetryExhausted stops further sends while retaining bounded backend observation. The
	// flag also distinguishes a later evidenced expiry from an ordinary order deadline.
	NonceRetryExhausted bool
	// EstimateRetries counts unsigned transient/undecoded retries independently of signed retries.
	EstimateRetries   int
	EstimateKind      estimateRevertKind
	EstimateErrorName string
	// RetryRetired prevents permanent unsigned failures from being re-armed by stale open listings.
	RetryRetired bool
	// NonceConflict identifies rejected initial nonce work.
	// It needs fresh protocol reconciliation but does not spend the signed retry budget.
	NonceConflict bool
	RetryAt       time.Time
	RetryDeadline time.Time
	// IncludedAt is the block a confirmed fill landed in; zero until then. A snapshot read at or
	// after it already reflects the fill, so the reservation is not subtracted from it.
	IncludedAt uint64
	// PeerFillObserved prevents repeated backend reconciliation from crediting the same order.
	PeerFillObserved bool
	// AwardPairObserved deduplicates passive pair verification within this existing order lifecycle.
	AwardPairObserved bool
	// AttemptHashes retains this process's signed transactions across replacements and retries.
	// It is guarded by store.mu and retained until the order is swept.
	AttemptHashes []common.Hash
}

// queuedOrder is the input to upsertQueued, carrying the fields known when an order is first polled.
type queuedOrder struct {
	OrderID string
	QuoteID string
}

// store is the filler's in-memory operational state. The HTTP server and the poll loop touch it
// concurrently, so every accessor is mutex-guarded.
type store struct {
	mu sync.Mutex
	// reservations hold the liquidity of won orders until they leave the active set, and the spend
	// of confirmed fills until their record is swept, so a snapshot older than the fill still
	// subtracts it. Writes happen under mu so an entry never outlives its order record.
	reservations liquidlane.CapacityLedger
	orders       map[string]*orderRecord // by orderId
	holds        map[string]time.Time    // when reservations without an order end: signed loan sales
	attempts     map[string]int          // by orderId
	now          func() time.Time
}

func newStore(now func() time.Time) *store {
	return &store{
		orders:   make(map[string]*orderRecord),
		holds:    make(map[string]time.Time),
		attempts: make(map[string]int),
		now:      now,
	}
}

// sweep evicts stale entries so the in-memory maps don't grow without bound over a long run:
// terminal orders (with their attempt counts) untouched for longer than terminalOrderTTL, and expired holds.
func (s *store) sweep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for id, rec := range s.orders {
		if !rec.Status.active() && now.Sub(rec.UpdatedAt) > terminalOrderTTL {
			delete(s.orders, id)
			delete(s.attempts, id)
			s.reservations.Delete(id)
		}
	}
	for id, until := range s.holds {
		if !now.Before(until) {
			delete(s.holds, id)
			s.reservations.Delete(id)
		}
	}
}

/* ───────── orders ───────── */

// upsertQueued re-arms unsigned failures and explicitly scheduled nonce retries. A retry
// requires both the backoff and another open-order poll. Other signed failures stay terminal.
func (s *store) upsertQueued(in queuedOrder) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	rec, ok := s.orders[in.OrderID]
	inserted := !ok
	if !ok {
		rec = &orderRecord{OrderID: in.OrderID, Status: statusQueued, CreatedAt: now}
		s.orders[in.OrderID] = rec
	}
	if rec.Status == statusFailed && rec.TxHash == (common.Hash{}) && !rec.RetryRetired {
		rec.Status = statusQueued
		rec.LastError = ""
	}
	if rec.Status == statusRetryWaiting && !now.Before(rec.RetryDeadline) {
		rec.Status = statusExpired
		s.reservations.Delete(in.OrderID)
	}
	if rec.Status == statusRetryWaiting && !now.Before(rec.RetryAt) {
		rec.Status = statusQueued
		rec.NonceConflict = false
		rec.TxHash = common.Hash{} // protocol reconciliation authorized a fresh attempt
		rec.LastError = ""
		rec.RetryAt = time.Time{}
	}
	rec.QuoteID = parse.OrDefault(in.QuoteID, rec.QuoteID)
	rec.UpdatedAt = now
	return inserted
}

// markAwardPairObserved shares the existing order lifetime; it changes no execution/retry state.
func (s *store) markAwardPairObserved(orderID string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	record := s.orders[orderID]
	if record == nil || record.AwardPairObserved {
		return time.Time{}, false
	}
	record.AwardPairObserved = true
	return record.CreatedAt, true
}

func (s *store) order(orderID string) *orderRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneOrder(s.orders[orderID])
}

// activeOrders returns copies of orders in a non-terminal state.
func (s *store) activeOrders() []*orderRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*orderRecord, 0, len(s.orders))
	for _, rec := range s.orders {
		if rec.Status.active() {
			out = append(out, cloneOrder(rec))
		}
	}
	return out
}

// ordersAwaitingSubmission returns won orders still to be sent, oldest award first.
func (s *store) ordersAwaitingSubmission() []*orderRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*orderRecord, 0, len(s.orders))
	for _, rec := range s.orders {
		if rec.Status.awaitsSubmission() {
			out = append(out, cloneOrder(rec))
		}
	}
	slices.SortFunc(out, func(a, b *orderRecord) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.OrderID, b.OrderID))
	})
	return out
}

func (s *store) activeOrderMetrics() (int, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	count := 0
	var oldest time.Duration
	for _, rec := range s.orders {
		if !rec.Status.active() {
			continue
		}
		count++
		oldest = max(oldest, now.Sub(rec.CreatedAt))
	}
	return count, oldest
}

// markStatus sets the status and optional txHash/lastError.
func (s *store) markStatus(orderID string, status orderStatus, txHash common.Hash, lastErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.orders[orderID]
	if !ok {
		return
	}
	s.markStatusLocked(rec, status, txHash, lastErr)
}

// markFilled records terminal backend completion and reports its first non-local transaction.
func (s *store) markFilled(orderID string, txHash common.Hash) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.orders[orderID]
	if rec == nil {
		return false
	}
	peer := txHash != (common.Hash{}) && !slices.Contains(rec.AttemptHashes, txHash) && !rec.PeerFillObserved
	if peer {
		rec.PeerFillObserved = true
	}
	s.markStatusLocked(rec, statusFilled, txHash, "")
	return peer
}

func (s *store) markStatusLocked(rec *orderRecord, status orderStatus, txHash common.Hash, lastErr string) {
	rec.Status = status
	rec.NonceConflict = false
	if !status.active() && rec.IncludedAt == 0 {
		// Nothing was spent. A confirmed spend stays until sweep for older snapshots.
		s.reservations.Delete(rec.OrderID)
	}
	if txHash != (common.Hash{}) {
		rec.TxHash = txHash
	}
	rec.LastError = lastErr
	rec.UpdatedAt = s.now()
}

// markExpired returns the recorded transaction hash and whether the order expired after retry
// exhaustion. The store lock keeps the metric gate atomic with the status update.
func (s *store) markExpired(orderID string, txHash common.Hash, lastErr string) (common.Hash, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.orders[orderID]
	if rec == nil || !rec.Status.active() {
		return txHash, false
	}
	exhausted := rec.NonceRetryExhausted
	s.markStatusLocked(rec, statusExpired, txHash, lastErr)
	return rec.TxHash, exhausted
}

// markNonceRetryExhausted retires resubmission, while keeping backend settlement observation until
// the order's existing deadline. It reports the first transition for one bounded workflow event.
func (s *store) markNonceRetryExhausted(orderID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.orders[orderID]
	if rec == nil || rec.Status != statusNonceUncertain || rec.NonceRetryExhausted {
		return false
	}
	rec.NonceRetryExhausted = true
	rec.LastError = "nonce retry budget exhausted"
	rec.UpdatedAt = s.now()
	return true
}

// markNonceUncertain retains the result category while fresh backend state is unavailable.
// The caller holds per-order execution ownership, and this state remains guarded by the store mutex.
func (s *store) markNonceUncertain(orderID string, txHash common.Hash, lastErr string, conflict bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.orders[orderID]; rec != nil {
		rec.Status = statusNonceUncertain
		rec.NonceConflict = conflict
		rec.TxHash = txHash
		rec.LastError = lastErr
		rec.UpdatedAt = s.now()
	}
}

// markNonceUsed retires sending and releases unused capacity immediately. Backend observation
// remains active only to distinguish a fill from explicit invalidation; it never re-arms this order.
func (s *store) markNonceUsed(orderID string, lastErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.orders[orderID]; rec != nil {
		rec.Status = statusNonceUsed
		rec.NonceConflict = false
		rec.LastError = lastErr
		rec.UpdatedAt = s.now()
		s.reservations.Delete(orderID)
	}
}

// markEstimateReverted retains the protocol decision until backend reconciliation. The per-order
// execution owner writes it; all polling and submission access stays under the ordinary store lock.
func (s *store) markEstimateReverted(orderID string, kind estimateRevertKind, name, lastErr string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.orders[orderID]; rec != nil {
		rec.Status = statusEstimateReverted
		rec.EstimateKind, rec.EstimateErrorName = kind, name
		rec.NonceConflict = false
		rec.LastError = lastErr
		rec.UpdatedAt = s.now()
		if kind == estimateRevertFatal || kind == estimateRevertExpired {
			s.reservations.Delete(orderID)
		}
	}
}

// markEstimateFailed reports a permanent failure only once and prevents unsigned re-arming.
func (s *store) markEstimateFailed(orderID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.orders[orderID]
	if rec == nil || rec.Status != statusEstimateReverted {
		return false
	}
	rec.RetryRetired = true
	s.markStatusLocked(rec, statusFailed, common.Hash{}, rec.LastError)
	return true
}

// expireFatalEstimate ends unresolved observation while retaining the known simulation cause.
// The store lock gates its diagnostic once; no failed-fill outcome is inferred from backend absence.
func (s *store) expireFatalEstimate(orderID string) (revertName, cause string, expired bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.orders[orderID]
	if rec == nil || rec.Status != statusEstimateReverted || rec.EstimateKind != estimateRevertFatal {
		return "", "", false
	}
	s.markStatusLocked(rec, statusExpired, common.Hash{}, rec.LastError)
	return rec.EstimateErrorName, rec.LastError, true
}

// scheduleEstimateRetry bounds transient or undecoded simulation failures without spending the signed retry
// budget. Like a nonce retry, another open-order poll must re-arm it after this backoff.
func (s *store) scheduleEstimateRetry(orderID string, limit int, retryAt time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.orders[orderID]
	if rec == nil || rec.Status != statusEstimateReverted || rec.EstimateRetries >= limit {
		return false
	}
	rec.EstimateRetries++
	rec.Status = statusRetryWaiting
	rec.RetryAt = retryAt
	rec.UpdatedAt = s.now()
	return true
}

// reserve replaces an active order's reservation. It refuses an order that has already left the
// active set, so a plan finishing after a terminal transition cannot leak capacity.
func (s *store) reserve(orderID string, reservations liquidlane.CapacityReservations) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.orders[orderID]
	switch {
	case !ok:
		return errors.New("order is no longer tracked")
	case !rec.Status.active():
		return errors.Errorf("order status %s is not active", rec.Status)
	case rec.Status == statusNonceUsed:
		return errors.New("order nonce is already used")
	case !s.reservations.Set(orderID, reservations):
		return errors.Errorf("reservations %v are not valid", reservations)
	}
	return nil
}

// setHold reserves liquidity for a sale that no order tracks.
func (s *store) setHold(id string, reservations liquidlane.CapacityReservations, until time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.reservations.Set(id, reservations) {
		return errors.Errorf("reservations %v are not valid", reservations)
	}
	s.holds[id] = until
	return nil
}

// releaseHold drops the hold of a sale that was not signed.
func (s *store) releaseHold(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.holds, id)
	s.reservations.Delete(id)
}

// reserved reports whether an order already holds a reservation.
func (s *store) reserved(orderID string) bool {
	return s.reservations.Has(orderID)
}

// pendingReservations is the liquidity won orders hold against inventory, without one order so it
// can plan its own replacement. Before a fill is confirmed its reservation is always subtracted.
// After, a snapshot read before the inclusion block still subtracts the spend, whether or not the
// backend has since reported the order filled, while one read at or after it does not, since it
// already reflects the fill. Missing capacities retain their reservations.
func (s *store) pendingReservations(excludedOrderID string, inventory []solverInventory) liquidlane.CapacityReservations {
	blocks := snapshotBlocks(inventory)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reservations.SnapshotIf(func(orderID string, capacityID liquidlane.CapacityID) bool {
		if orderID == excludedOrderID {
			return false
		}
		if until, ok := s.holds[orderID]; ok {
			return s.now().Before(until)
		}
		rec := s.orders[orderID]
		if rec == nil || rec.IncludedAt == 0 {
			return true
		}
		block, known := blocks[capacityID]
		return !known || block < rec.IncludedAt
	})
}

// snapshotBlocks is the oldest observation block per capacity.
func snapshotBlocks(inventory []solverInventory) map[liquidlane.CapacityID]uint64 {
	blocks := make(map[liquidlane.CapacityID]uint64, len(inventory))
	for _, item := range inventory {
		capacityID := liquidlane.RouteCapacityID(item.Route)
		block, seen := blocks[capacityID]
		if !seen || item.BlockNumber < block {
			blocks[capacityID] = item.BlockNumber
		}
	}
	return blocks
}

// markIncluded records the block a confirmed fill landed in.
func (s *store) markIncluded(orderID string, block uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.orders[orderID]; rec != nil {
		rec.IncludedAt = block
	}
}

// boundUnsignedWork sets the deadline after which unsigned preparation of an order expires locally.
// A bound already recorded for a nonce retry is kept.
func (s *store) boundUnsignedWork(orderID string, deadline time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.orders[orderID]; rec != nil && rec.RetryDeadline.IsZero() {
		rec.RetryDeadline = deadline
	}
}

// recordAttempt increments and returns the attempt count for an order.
func (s *store) recordAttempt(orderID string, hashes ...common.Hash) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec := s.orders[orderID]; rec != nil {
		for _, hash := range hashes {
			if hash != (common.Hash{}) && !slices.Contains(rec.AttemptHashes, hash) {
				rec.AttemptHashes = append(rec.AttemptHashes, hash)
			}
		}
	}
	s.attempts[orderID]++
	return s.attempts[orderID]
}

// scheduleNonceRetry follows an abandoned fill or uncertain nonce result whose backend
// order remains open. Initial conflicts do not consume the configured accepted-execution retry
// budget; other unknown outcomes retain that budget across re-queueing.
func (s *store) scheduleNonceRetry(
	orderID string, limit int, retryAt, deadline time.Time, txHash common.Hash, lastErr string,
) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec := s.orders[orderID]
	if rec == nil || rec.NonceRetryExhausted || (!rec.NonceConflict && rec.NonceRetries >= limit) {
		return false
	}
	if !rec.NonceConflict {
		rec.NonceRetries++
	}
	rec.Status = statusRetryWaiting
	rec.TxHash = txHash
	rec.LastError = lastErr
	rec.UpdatedAt = s.now()
	rec.RetryAt = retryAt
	rec.RetryDeadline = deadline
	return true
}

func cloneOrder(rec *orderRecord) *orderRecord {
	if rec == nil {
		return nil
	}
	cp := *rec
	cp.AttemptHashes = slices.Clone(rec.AttemptHashes)
	return &cp
}
