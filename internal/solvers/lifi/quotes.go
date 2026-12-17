package lifi

import (
	"context"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solvers/lifi/strategies/types"
	"github.com/symbioticfi/vault-solver/internal/tokenpolicy"
)

const (
	initialQuoteSuspensionBackoff = time.Second
	maximumQuoteSuspensionBackoff = 30 * time.Second
)

type quoteSubmitter interface {
	submitQuotes(ctx context.Context, quotes []types.Quote) error
}

type quoteSubmitFunc func(context.Context, []types.Quote) error

func (f quoteSubmitFunc) submitQuotes(ctx context.Context, quotes []types.Quote) error {
	return f(ctx, quotes)
}

type quotePairKey struct {
	fromAsset    common.Address
	toAsset      common.Address
	fromDecimals int
	toDecimals   int
}

type quotePairState struct {
	fingerprint string
	expiry      int64
	quotes      []types.Quote
}

type quoteState struct {
	active      map[quotePairKey]quotePairState
	renewBefore time.Duration
}

func (s *Solver) quoteLoop(
	ctx context.Context,
	routes []route,
	refresh <-chan struct{},
	feedConnections <-chan context.Context,
) error {
	ticker := time.NewTicker(s.cfg.QuoteInterval)
	defer ticker.Stop()
	laneStateChanges, unsubscribe := s.subscribeTransactionLaneState()
	defer unsubscribe()

	state := newQuoteState(max(s.cfg.QuoteInterval, s.cfg.QuoteTTL/3))
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(
			context.WithoutCancel(ctx),
			s.cfg.OrderServer.HTTPTimeout,
		)
		defer cancel()
		s.suspendQuotes(shutdownCtx, state)
		if err := shutdownCtx.Err(); err != nil && len(state.active) > 0 {
			observability.Log(shutdownCtx).Error(err, "quote shutdown incomplete", "activePairs", len(state.active))
		}
	}()
	var lastBlock uint64
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case connectionCtx := <-feedConnections:
			state.forceRenewal()
			connectedCtx, stopConnected := context.WithCancel(connectionCtx)
			stopOnShutdown := context.AfterFunc(ctx, stopConnected)
			//nolint:contextcheck // connectedCtx is cancelled by either the feed connection or quote-loop context.
			s.runConnectedQuoteLoop(
				connectedCtx, routes, refresh, ticker.C, laneStateChanges, state, &lastBlock,
			)
			_ = stopOnShutdown()
			stopConnected()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.suspendQuotes(ctx, state)
		case <-refresh:
			s.suspendQuotes(ctx, state)
		case <-ticker.C:
			s.suspendQuotes(ctx, state)
		case <-laneStateChanges:
			// A coalesced signal may represent pause followed by resume. Always retire any curve
			// first so a missed intermediate state cannot leave a pre-pause commitment live.
			s.suspendQuotes(ctx, state)
		}
	}
}

func (s *Solver) runConnectedQuoteLoop(
	ctx context.Context,
	routes []route,
	refresh <-chan struct{},
	ticks <-chan time.Time,
	laneStateChanges <-chan struct{},
	state *quoteState,
	lastBlock *uint64,
) {
	s.refreshQuotes(ctx, routes, state)
	for {
		select {
		case <-ctx.Done():
			return
		case <-refresh:
			s.refreshQuotes(ctx, routes, state)
		case <-ticks:
			if s.shouldRefreshQuotes(ctx, state, lastBlock) {
				s.refreshQuotes(ctx, routes, state)
			}
		case <-laneStateChanges:
			// Signals are deliberately coalesced. Retire the current curve even when the latest
			// state is already ready, then republish from fresh state below.
			s.suspendQuotes(ctx, state)
			if s.transactionLaneReady() {
				state.forceRenewal()
				s.refreshQuotes(ctx, routes, state)
			}
		}
	}
}

func (s *Solver) transactionLaneReady() bool {
	return s.txLaneState != nil && s.txLaneState.LaneReady()
}

// laneNotReadyReason names which half of LaneReady failed when the lane exposes it.
func (s *Solver) laneNotReadyReason() string {
	type laneDetail interface {
		Available() bool
		Idle() bool
	}
	if s.txLaneState == nil {
		return "no transaction lane is configured"
	}
	if lane, ok := s.txLaneState.(laneDetail); ok {
		return fmt.Sprintf("transaction lane is not ready: available %t, idle %t", lane.Available(), lane.Idle())
	}
	return "transaction lane is not ready"
}

func (s *Solver) subscribeTransactionLaneState() (<-chan struct{}, func()) {
	if s.txLaneState == nil {
		return nil, func() {}
	}
	return s.txLaneState.SubscribeLaneState()
}

func (s *Solver) suspendQuotes(ctx context.Context, state *quoteState) {
	ctx, end := tracer.Start(ctx, "lifi.quotes.suspend")
	var err error
	defer func() { end(err) }()

	timer := observability.StartOperation(s.operationObservers().quoteSuspend)
	outcome := observability.ExternalOperationError
	defer func() { timer.Finish(ctx, outcome) }()

	backoff := initialQuoteSuspensionBackoff
	var retries observability.Retries
	for {
		var removed int
		removed, err = s.reconcileQuotes(ctx, state, nil, nil, s.wallNow())
		if err == nil {
			retries.Ok(ctx)
			outcome = observability.ExternalOperationSuccess
			s.observeQuoteRefresh(state)
			if removed > 0 {
				observability.Log(ctx).Info("quotes suspended", "removedPairs", removed)
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		retries.Fail(ctx, err, "quote suspension: expire active quotes; retrying", "backoff", backoff.String())
		if !waitForRetry(ctx, backoff) {
			return
		}
		backoff = min(2*backoff, maximumQuoteSuspensionBackoff)
	}
}

// reconcileQuotes publishes the curve change as the lifi.quotes.reconcile stage; the order-server
// calls it makes nest under it as client spans.
func (s *Solver) reconcileQuotes(
	ctx context.Context, state *quoteState, quotes []types.Quote, inventory []liquidlane.Inventory, now time.Time,
) (removed int, err error) {
	ctx, end := tracer.Start(ctx, "lifi.quotes.reconcile")
	defer func() { end(err) }()
	removed, err = state.reconcile(ctx, quoteSubmitFunc(func(ctx context.Context, batch []types.Quote) error {
		err := s.orders.submitQuotes(ctx, batch)
		if err != nil {
			s.observeQuoteSubmitError(ctx, batch, inventory)
		} else {
			s.observeStandingQuoteSubmission(batch, inventory)
		}
		return err
	}), quotes, now)
	s.observeStandingQuoteSnapshot(ctx, state, inventory, err)
	return removed, err
}

// decideQuotes runs the strategy as the lifi.quotes.decide stage.
func (s *Solver) decideQuotes(
	ctx context.Context, input types.QuoteInput,
) (out types.QuoteOutput, err error) {
	ctx, end := tracer.Start(ctx, "lifi.quotes.decide", observability.AttrStrategy.String(s.cfg.Strategy.Name))
	defer func() { end(err) }()
	return s.strategy.DecideQuotes(ctx, input)
}

func (s *Solver) shouldRefreshQuotes(ctx context.Context, state *quoteState, lastBlock *uint64) bool {
	if s.cfg.QuoteRefreshMode != quoteRefreshModeBlock {
		return true
	}
	needsRenewal := state.needsRenewal(s.wallNow())
	block, err := s.reader.latestBlockNumber(ctx)
	if err != nil {
		s.retries.blockReads.Fail(ctx, err, "quote refresh: read latest block")
		return needsRenewal
	}
	s.retries.blockReads.Ok(ctx)
	if block == *lastBlock && !needsRenewal {
		return false
	}
	*lastBlock = block
	return true
}

func (s *Solver) refreshQuotes(ctx context.Context, routes []route, state *quoteState) {
	ctx, end := tracer.Start(ctx, "lifi.quotes.refresh")
	var err error
	defer func() { end(err) }()

	timer := observability.StartOperation(s.operationObservers().quoteRefresh)
	outcome := observability.ExternalOperationError
	defer func() { timer.Finish(ctx, outcome) }()

	if !s.transactionLaneReady() {
		s.observeQuoteBuildRejections(ctx, nil, types.QuoteOutput{}, "lane_unavailable")
		outcome = observability.ExternalOperationSkipped
		reason := s.laneNotReadyReason()
		observability.Decline(ctx, "quotes_skipped", reason)
		observability.Log(ctx).V(1).Info(
			"quote refresh skipped: transaction lane unavailable",
			"reason", reason,
			"activePairs", len(state.active),
			"pendingFills", s.capacity.Len(),
		)
		timer.Finish(ctx, outcome)
		s.suspendQuotes(ctx, state)
		return
	}
	chainTime, err := s.now(ctx)
	if err != nil {
		s.observeQuoteBuildRejections(ctx, nil, types.QuoteOutput{}, "chain_time_error")
		s.retries.refreshes.Fail(ctx, err, "quote refresh: read latest block time")
		return
	}
	source, err := s.fillPath().quoteSource(ctx, routes, chainTime)
	if err != nil {
		s.observeQuoteBuildRejections(ctx, nil, types.QuoteOutput{}, "snapshot_error")
		s.retries.refreshes.Fail(ctx, err, "quote refresh: read routes")
		return
	}
	maxFeePerGas := new(big.Int)
	if s.cfg.Gas != nil {
		maxFeePerGas, err = s.readMaxFeePerGas(ctx)
		if err != nil {
			s.observeQuoteBuildRejections(ctx, nil, types.QuoteOutput{}, "gas_price_error")
			s.retries.refreshes.Fail(ctx, err, "quote refresh: read max fee per gas")
			return
		}
	}
	inventory, direct, discountBases := source.inventory, source.direct, source.discountBases
	var metadataTokens []common.Address
	for _, item := range inventory {
		metadataTokens = append(metadataTokens, item.TokenIn, item.TokenOut)
	}
	if s.warmMetadata != nil {
		s.warmMetadata(metadataTokens)
	}
	reservations := s.fillPath().reservations(inventory)
	serverTime := s.wallNow()
	out, err := s.decideQuotes(ctx, types.QuoteInput{
		Solver:            s.cfg.Executor,
		Inventory:         inventory,
		Reservations:      reservations,
		SingleRouteTokens: source.singleRouteTokens,
		GasSnapshot:       source.gasSnapshot,
		GasPrices:         source.gasPrices,
		MaxFeePerGas:      maxFeePerGas,
		ChainTime:         chainTime,
		ServerTime:        serverTime,
		QuoteExpiresAt:    serverTime.Add(s.cfg.QuoteTTL),
	})
	if err != nil {
		s.observeQuoteBuildRejections(ctx, inventory, types.QuoteOutput{}, "strategy_error")
		observability.ErrorUnlessCanceled(ctx, err, "quote refresh: strategy")
		return
	}
	// Failure affects attribution only: preserve the same inventory/strategy/publication path.
	var unavailableDiscounts []liquidlane.Inventory
	if source.discountErr != nil {
		unavailableDiscounts = discountBases
	}
	s.observeQuoteBuildRejections(ctx, inventory, out, "", unavailableDiscounts...)
	earliestExpiry, latestExpiry := quoteExpiryBounds(out.Quotes)
	if len(out.Quotes) == 0 {
		observability.Log(ctx).V(1).Info(
			"quote refresh: strategy produced no quotes",
			"inventory", len(inventory),
			"directInventory", len(direct),
			"physicalInventory", len(discountBases),
			"discountInventory", len(inventory)-len(direct),
			"reservationDomains", len(reservations),
			"gasAccounting", s.cfg.Gas != nil,
			"pricingMaxFeePerGas", maxFeePerGas.String(),
		)
	} else {
		observability.Log(ctx).V(1).Info(
			"quote plan selected",
			"quotePairs", len(out.Quotes),
			"quoteRanges", quoteRangeCount(out.Quotes),
			"earliestExpiry", earliestExpiry,
			"latestExpiry", latestExpiry,
		)
	}
	if !s.transactionLaneReady() {
		s.observeQuoteBuildRejections(ctx, inventory, types.QuoteOutput{}, "lane_unavailable")
		outcome = observability.ExternalOperationSkipped
		reason := s.laneNotReadyReason()
		observability.Decline(ctx, "quotes_skipped", reason)
		observability.Log(ctx).V(1).Info(
			"quote plan discarded: transaction lane unavailable",
			"reason", reason,
			"quotePairs", len(out.Quotes),
			"quoteRanges", quoteRangeCount(out.Quotes),
		)
		timer.Finish(ctx, outcome)
		s.suspendQuotes(ctx, state)
		return
	}
	removed, err := s.reconcileQuotes(ctx, state, out.Quotes, inventory, serverTime)
	if err != nil {
		s.retries.refreshes.Fail(ctx, err, "quote refresh: submit quotes", "quotes", len(out.Quotes))
		return
	}
	s.retries.refreshes.Ok(ctx)
	s.observeQuoteRefresh(state)
	outcome = observability.ExternalOperationSuccess
	if source.degraded {
		outcome = observability.ExternalOperationDegraded
	}
	observability.Log(ctx).Info(
		"quotes reconciled",
		"quotes", len(out.Quotes),
		"quoteRanges", quoteRangeCount(out.Quotes),
		"activePairs", len(state.active),
		"removedPairs", removed,
		"inventory", len(inventory),
		"directInventory", len(direct),
		"physicalInventory", len(discountBases),
		"discountInventory", len(inventory)-len(direct),
		"reservationDomains", len(reservations),
		"pendingFills", s.capacity.Len(),
		"gasAccounting", s.cfg.Gas != nil,
		"pricingMaxFeePerGas", maxFeePerGas.String(),
		"earliestExpiry", earliestExpiry,
		"latestExpiry", latestExpiry,
	)
}

func quoteRangeCount(quotes []types.Quote) int {
	ranges := 0
	for _, quote := range quotes {
		ranges += len(quote.Ranges)
	}
	return ranges
}

func quoteExpiryBounds(quotes []types.Quote) (earliest, latest int64) {
	for _, quote := range quotes {
		if earliest == 0 || quote.Expiry < earliest {
			earliest = quote.Expiry
		}
		if quote.Expiry > latest {
			latest = quote.Expiry
		}
	}
	return earliest, latest
}

func filterQuoteInventory(inventory []liquidlane.Inventory, policy tokenpolicy.Policy) []liquidlane.Inventory {
	filtered := make([]liquidlane.Inventory, 0, len(inventory))
	for _, item := range inventory {
		if policy.Allows(item.TokenIn) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func newQuoteState(renewBefore time.Duration) *quoteState {
	return &quoteState{
		active: make(map[quotePairKey]quotePairState), renewBefore: renewBefore,
	}
}

func (s *quoteState) forceRenewal() {
	for key, pair := range s.active {
		pair.expiry = 0
		s.active[key] = pair
	}
}

func (s *quoteState) needsRenewal(now time.Time) bool {
	deadline := now.Add(s.renewBefore).Unix()
	for _, pair := range s.active {
		if pair.expiry <= deadline {
			return true
		}
	}
	return false
}

func (s *quoteState) activeQuoteCount() int {
	count := 0
	for _, pair := range s.active {
		count += len(pair.quotes)
	}
	return count
}

func (s *quoteState) reconcile(
	ctx context.Context,
	submitter quoteSubmitter,
	quotes []types.Quote,
	now time.Time,
) (int, error) {
	next := indexQuotePairs(quotes)
	expire := make([]quotePairKey, 0)
	publish := make(map[quotePairKey]bool, len(next))
	for key, current := range s.active {
		upcoming, ok := next[key]
		if !ok {
			expire = append(expire, key)
			continue
		}
		if shouldReplaceQuotePair(current, upcoming, now, s.renewBefore) {
			publish[key] = true
		}
	}
	for key := range next {
		if _, ok := s.active[key]; !ok {
			publish[key] = true
		}
	}
	publishKeys := make([]quotePairKey, 0, len(publish))
	for key, enabled := range publish {
		if enabled {
			publishKeys = append(publishKeys, key)
		}
	}
	sort.Slice(publishKeys, func(i, j int) bool {
		return quotePairKeyString(publishKeys[i]) < quotePairKeyString(publishKeys[j])
	})
	sort.Slice(expire, func(i, j int) bool { return quotePairKeyString(expire[i]) < quotePairKeyString(expire[j]) })
	toPublish := make([]types.Quote, 0, len(quotes)+len(expire))
	for _, key := range expire {
		for _, quote := range s.active[key].quotes {
			// Empty ranges are the order server's explicit withdrawal operation.
			quote.Ranges = nil
			toPublish = append(toPublish, quote)
		}
	}
	for _, key := range publishKeys {
		toPublish = append(toPublish, next[key].quotes...)
	}
	if len(toPublish) != 0 {
		if err := submitter.submitQuotes(ctx, toPublish); err != nil {
			// The server may have accepted a request even when the client did not
			// receive its response. Track every attempted pair conservatively so
			// disconnect suspension expires it before quoting resumes.
			for _, key := range publishKeys {
				uncertain := next[key]
				uncertain.expiry = 0
				s.active[key] = uncertain
			}
			return len(expire), err
		}
	}
	for _, key := range expire {
		delete(s.active, key)
	}
	for _, key := range publishKeys {
		s.active[key] = next[key]
	}
	return len(expire), nil
}

func shouldReplaceQuotePair(current, upcoming quotePairState, now time.Time, renewBefore time.Duration) bool {
	if current.fingerprint != upcoming.fingerprint || upcoming.expiry < current.expiry {
		return true
	}
	return current.expiry <= now.Add(renewBefore).Unix()
}

func indexQuotePairs(quotes []types.Quote) map[quotePairKey]quotePairState {
	grouped := make(map[quotePairKey][]types.Quote)
	for _, quote := range quotes {
		key := pairKey(quote)
		grouped[key] = append(grouped[key], quote)
	}

	out := make(map[quotePairKey]quotePairState, len(grouped))
	for key, pairQuotes := range grouped {
		fingerprints := make([]string, 0, len(pairQuotes))
		expiry := int64(0)
		for _, quote := range pairQuotes {
			ranges := make([]string, 0, len(quote.Ranges))
			for _, r := range quote.Ranges {
				ranges = append(ranges, bigString(r.MinAmount)+":"+bigString(r.MaxAmount)+":"+r.Quote)
			}
			fingerprints = append(fingerprints, strings.ToLower(quote.ExclusiveFor.Hex())+":"+strings.Join(ranges, ","))
			if expiry == 0 || quote.Expiry < expiry {
				expiry = quote.Expiry
			}
		}
		sort.Strings(fingerprints)
		out[key] = quotePairState{
			fingerprint: strings.Join(fingerprints, "|"),
			expiry:      expiry,
			quotes:      append([]types.Quote(nil), pairQuotes...),
		}
	}
	return out
}

func pairKey(quote types.Quote) quotePairKey {
	return quotePairKey{
		fromAsset: quote.FromAsset, toAsset: quote.ToAsset,
		fromDecimals: quote.FromDecimals, toDecimals: quote.ToDecimals,
	}
}

func quotePairKeyString(key quotePairKey) string {
	return strings.Join([]string{
		strings.ToLower(key.fromAsset.Hex()), strings.ToLower(key.toAsset.Hex()),
		strconv.Itoa(key.fromDecimals), strconv.Itoa(key.toDecimals),
	}, ":")
}

func bigString(n *big.Int) string {
	if n == nil {
		return "<nil>"
	}
	return n.String()
}
