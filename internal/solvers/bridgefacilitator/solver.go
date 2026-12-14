// Package bridgefacilitator implements the 3F (Grunt) Bridge Facilitator solver: it discovers
// bridge-loan auctions via the 3F API, snapshots adapter state for a trusted strategy, signs the
// returned offers, and realizes repaid loans back into the vault. It self-registers with the solver
// framework via init().
package bridgefacilitator

import (
	"cmp"
	"context"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/go-logr/logr"
	"gopkg.in/yaml.v3"

	"github.com/symbioticfi/vault-solver/api/threef"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solver"
	"github.com/symbioticfi/vault-solver/internal/solvers/bridgefacilitator/strategies/types"
	threefrates "github.com/symbioticfi/vault-solver/internal/threef"
)

var errRequiredFieldMissing = errors.New("required field missing from API response")

// offerStatusSubmitted is the only status under which 3F has not acted on an offer yet, so the solver
// may still replace it (top-up or re-price) by re-posting with its nonce.
const offerStatusSubmitted = "SUBMITTED"

// offerStatusSucceeded marks an offer 3F reports as funded. It stops reserving liquidity once the
// adapter's on-chain request list confirms the loan (see offerTracker.dropFunded); until then it
// stays live, so a status the chain does not yet back never frees budget.
const offerStatusSucceeded = "SUCCEEDED"

// offerStatusIgnored are 3F offer statuses that are not live coverage when reconciling the cache: a
// FAILED consume, a NOT_ACCEPTED bid, or a CANCELLED offer won't cover the auction, so discovery should
// re-offer.
var offerStatusIgnored = map[string]bool{
	"FAILED":       true,
	"NOT_ACCEPTED": true,
	"CANCELLED":    true,
	"CANCELED":     true,
}

// Name is the registry key that selects this solver from config.
const Name = "3f-bridge-facilitator"

//nolint:gochecknoinits // self-registration with the solver framework is the intended plugin pattern.
func init() {
	solver.Register(Name, factory)
}

// Solver owns the 3F Bridge Facilitator lifecycle and delegates offer decisions to strategy.
type Solver struct {
	cfg        *Config
	deps       solver.Deps
	api        *apiClient
	reader     *reader
	txManager  transactionSender
	strategy   types.Strategy
	log        logr.Logger
	laneReady  func() bool    // shared txmanager lane state; safe for the single Run goroutine
	signerAddr common.Address // the solver's own signer address (diagnostics only), set in factory
	probe      signerProbe    // one-time (hash, sig) used to validate offer-signer authorization, set in factory
	nonceSeq   atomic.Uint64
	offers     *offerTracker                     // live (adapter, auction) offers and their principal (Run goroutine only)
	funded     map[common.Address]map[int64]bool // auctions each adapter's last listing showed funded (Run goroutine only)
	targets    []Target                          // current resolved snapshot; owned exclusively by the Run goroutine
	// targetsAuthoritative records whether targets covers the complete configured/discovered source.
	// A partial refresh still installs its safe subset, but derived metric freshness must stay retained.
	targetsAuthoritative bool
	metrics              *threeFMetrics
	operations           threeFOperationObservers
	// links remembers each submitted offer's span so the later redeem and the API's offer listing can
	// point back at it (spec §12). Process-local and best effort; a miss changes nothing.
	links *observability.SpanLinks
	// Retried reads of the discover and reconcile passes; a failure keeps the last known state.
	// Per-adapter reads keep a streak for each adapter, keyed by its address.
	auctionListings observability.Retries
	offerListings   observability.KeyedRetries
	exposureReads   observability.KeyedRetries
}

func deduplicateAdapters(adapters []common.Address) []common.Address {
	unique := make([]common.Address, 0, len(adapters))
	seen := make(map[common.Address]struct{}, len(adapters))
	for _, adapter := range adapters {
		if _, ok := seen[adapter]; ok {
			continue
		}
		seen[adapter] = struct{}{}
		unique = append(unique, adapter)
	}
	return unique
}

func factory(raw yaml.Node, deps solver.Deps) (solver.Solver, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}

	api := newAPIClient(cfg.APIBaseURL, deps.Signer, deps.Chain.ChainID(), cfg.HTTPTimeout, deps.Log.WithName(Name))
	offerStrategy, err := newStrategy(cfg.Strategy)
	if err != nil {
		return nil, err
	}

	probe, err := newSignerProbe(deps.Signer)
	if err != nil {
		return nil, err
	}
	var (
		metrics    *threeFMetrics
		operations threeFOperationObservers
	)
	if deps.Metrics != nil {
		metrics, err = newThreeFMetrics(deps.Metrics.Registerer(), cfg.Strategy.Name)
		if err != nil {
			return nil, err
		}
		operations = metrics.operations
	}

	s := &Solver{
		cfg:        cfg,
		deps:       deps,
		api:        api,
		reader:     newReader(deps.Chain, cfg.LiquidityLens),
		txManager:  deps.TxManager,
		strategy:   offerStrategy,
		log:        deps.Log.WithName(Name),
		laneReady:  deps.TxManager.LaneReady,
		signerAddr: deps.Signer.Address(),
		probe:      probe,
		offers:     newOfferTracker(),
		metrics:    metrics,
		operations: operations,
		links:      observability.NewSpanLinks(),
	}
	// The reads run on the discover cadence, which can be longer than the escalation window.
	s.auctionListings.Interval = cfg.Intervals.Discover
	s.offerListings.Interval = cfg.Intervals.Discover
	s.exposureReads.Interval = cfg.Intervals.Discover
	// Seed the offer nonce sequence from the wall clock so it stays monotonic across restarts.
	s.nonceSeq.Store(uint64(time.Now().UnixNano()))
	return s, nil
}

// Name identifies the solver.
func (s *Solver) Name() string { return Name }

// Run drives discovery/offer, redemption, and reconciliation on their configured cadences until
// ctx is cancelled.
func (s *Solver) Run(ctx context.Context) error {
	// Build the initial explicit-or-factory snapshot. A successfully empty factory is valid: the
	// daemon stays alive and picks up future entities on a discovery tick.
	if err := s.refreshTargetsAndHydrate(ctx); err != nil {
		return err
	}
	// Preserve the explicit-list fail-closed startup contract. Factory-discovered deployments may
	// start empty because later registry entries are expected.
	if s.cfg.Targets != nil && len(s.targets) == 0 {
		return errors.Errorf("no configured adapter passed startup validation (must resolve and accept this solver %s as an authorized offer signer via ERC-1271); see per-adapter warnings above", s.signerAddr.Hex())
	}

	observability.Log(ctx).Info("starting",
		"adapters", len(s.targets),
		"apiBaseUrl", s.cfg.APIBaseURL,
		"discover", s.cfg.Intervals.Discover.String(),
		"redeem", s.cfg.Redeem,
	)

	discoverT := time.NewTicker(s.cfg.Intervals.Discover)
	reconcileT := time.NewTicker(s.cfg.Intervals.Reconcile)
	defer discoverT.Stop()
	defer reconcileT.Stop()
	// A nil channel never fires, so a disabled redeem loop drops out of the select.
	var redeemC <-chan time.Time
	if s.cfg.Redeem {
		redeemT := time.NewTicker(s.cfg.Intervals.RedeemPoll)
		defer redeemT.Stop()
		redeemC = redeemT.C
	}

	// Run one pass immediately rather than waiting a full interval.
	s.discoverAndOffer(ctx)
	if s.cfg.Redeem {
		s.redeemAll(ctx)
	}

	adapterRefreshes := observability.Retries{Interval: s.cfg.Intervals.Discover}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-discoverT.C:
			if err := s.refreshTargetsAndHydrate(ctx); err != nil {
				adapterRefreshes.Fail(ctx, err, "refresh adapters; keeping last-known-good targets")
			} else {
				adapterRefreshes.Ok(ctx)
			}
			s.discoverAndOffer(ctx)
		case <-redeemC:
			s.redeemAll(ctx)
		case <-reconcileT.C:
			s.reconcile(ctx)
		}
	}
}

// reconcileOffers re-lists each target adapter's live offers from the 3F API and replaces that adapter's
// offer cache with them, so coverage reflects our own offers and any made out of band. The poll is
// authoritative. Best-effort: one adapter's list failure can't block the pass (its cache is left as-is).
func (s *Solver) reconcileOffers(ctx context.Context, targets []Target) bool {
	ctx, end := tracer.Start(ctx, "3f.offers.reconcile")
	// The stage fails when a listing or a field the solver acts on does; the first such error is the
	// one the span reports, the rest are logged per offer.
	var stageErr error
	defer func() { end(stageErr) }()

	now := time.Now()
	complete := true
	for _, t := range targets {
		listings := s.offerListings.For(t.Adapter.Hex())
		offers, err := s.api.listOffers(ctx, t.Adapter)
		if err != nil {
			complete = false
			if stageErr == nil {
				stageErr = err
			}
			listings.Fail(ctx, err, "reconcile offers: list offers", "adapter", t.Adapter.Hex())
			continue
		}
		listings.Ok(ctx)
		live := make(map[int64]offerState)
		funded := make(map[int64]bool)
		for _, o := range offers {
			offerLog := s.listedOfferLogger(observability.Log(ctx), t.Adapter, int64(o.AuctionId))
			status := strings.ToUpper(strings.TrimSpace(o.Status))
			if status == offerStatusSucceeded && o.AuctionId > 0 {
				funded[int64(o.AuctionId)] = true
			}
			if offerStatusIgnored[status] {
				observability.Decline(ctx, "offer_not_live", "offer status "+status)
				continue // failed/not-accepted/cancelled offers aren't live coverage
			}
			if status == "" {
				complete = false
				offerLog.Info("reconcile offers: empty status; retaining valid subset",
					"adapter", t.Adapter.Hex(), "offerId", o.Id)
			}
			exp, perr := parseUnixTime(o.Expiration)
			if perr != nil {
				complete = false
				if stageErr == nil {
					stageErr = perr
				}
				offerLog.Error(perr, "reconcile offers: malformed expiration; retaining valid subset",
					"adapter", t.Adapter.Hex(), "offerId", o.Id)
				continue
			}
			if !exp.After(now) {
				observability.Decline(ctx, "offer_not_live", fmt.Sprintf("offer on auction %d expired at %s", int64(o.AuctionId), exp.UTC().Format(time.RFC3339)))
				continue // valid, already-expired offer
			}
			principal, ok := new(big.Int).SetString(o.Amount, 10)
			if !ok || principal.Sign() < 0 {
				complete = false
				offerLog.Info("reconcile offers: malformed amount; retaining valid subset",
					"adapter", t.Adapter.Hex(), "offerId", o.Id)
				principal = nil
			}
			expectedReturn, ok := new(big.Int).SetString(o.ExpectedReturn, 10)
			if !ok || expectedReturn.Sign() < 0 {
				complete = false
				offerLog.Info("reconcile offers: malformed expectedReturn; retaining valid subset",
					"adapter", t.Adapter.Hex(), "offerId", o.Id)
				expectedReturn = nil
			}
			if o.AuctionId <= 0 {
				complete = false
				if stageErr == nil {
					stageErr = errRequiredFieldMissing
				}
				offerLog.Error(errRequiredFieldMissing, "reconcile offers: missing auction id; retaining valid subset",
					"adapter", t.Adapter.Hex(), "offerId", o.Id)
				continue
			}
			nonce, ok := new(big.Int).SetString(o.Nonce, 10)
			if !ok {
				complete = false // a top-up must re-sign with this nonce; without it the pass cannot offer safely
				offerLog.Info("reconcile offers: malformed nonce; retaining valid subset",
					"adapter", t.Adapter.Hex(), "offerId", o.Id)
				nonce = nil
			}
			// One live offer per (adapter, auction) is assumed; if the API ever lists more, an open one
			// beats a funded or minting one so it stays re-priceable, then the latest expiry wins.
			auctionID := int64(o.AuctionId)
			open := status == offerStatusSubmitted
			if cur, exists := live[auctionID]; !exists || (open && !cur.open) || (open == cur.open && exp.After(cur.expiry)) {
				live[auctionID] = offerState{
					id: int64(o.Id), expiry: exp, principal: principal, expectedReturn: expectedReturn, nonce: nonce,
					request: common.HexToAddress(o.RequestId),
					open:    open,
					funded:  status == offerStatusSucceeded,
				}
			}
		}
		s.offers.reconcileAdapter(t.Adapter, live)
		s.observeFills(ctx, t.Adapter, funded)
	}
	return complete
}

// observeFills counts the auctions 3F newly lists as funded on adapter. The first listing after
// start only records them, so a restart never counts an earlier fill.
func (s *Solver) observeFills(ctx context.Context, adapter common.Address, funded map[int64]bool) {
	if s.funded == nil {
		s.funded = make(map[common.Address]map[int64]bool)
	}
	prev, listed := s.funded[adapter]
	s.funded[adapter] = funded
	if !listed {
		return
	}
	count := 0
	for auction := range funded {
		if !prev[auction] {
			count++
			observability.Log(ctx).Info("3f offer funded", "adapter", adapter.Hex(), "auctionId", auction)
		}
	}
	s.metrics.observeFills(count)
}

// adapterOffering tracks one adapter's liquidity/exposure snapshot for one offer pass.
type adapterOffering struct {
	target Target
	st     exposureState
}

// discoverAndOffer lists open auctions, snapshots adapter liquidity/exposure once, delegates offer
// selection to the configured strategy, then signs and submits the returned execution offers.
func (s *Solver) discoverAndOffer(ctx context.Context) {
	ctx, end := tracer.Start(ctx, "3f.sync")
	// The pass fails only on the two calls that abort it outright; every stage records its own error
	// and every expected skip below is a decline.
	var passErr error
	defer func() { end(passErr) }()

	timer := observability.StartOperation(s.operations.offerRefresh)
	observeRefresh := func(outcome observability.ExternalOperationOutcome) {
		timer.Finish(ctx, outcome)
	}
	if !s.canCreateOffer() {
		observeRefresh(observability.ExternalOperationSkipped)
		observability.Decline(ctx, "offer_skipped", "transaction lane not ready")
		observability.Log(ctx).V(1).Info("skipping offer discovery: transaction lane not ready")
		return
	}
	if len(s.targets) == 0 {
		outcome := observability.ExternalOperationSuccess
		if !s.targetsAuthoritative {
			outcome = observability.ExternalOperationDegraded
		}
		observeRefresh(outcome)
		observability.Decline(ctx, "offer_skipped", "no resolved adapters")
		s.observeTargetDerivedState(threeFStateOffers, 0, true)
		return
	}
	auctions, err := s.api.listAuctions(ctx)
	if err != nil {
		passErr = err
		observeRefresh(observability.ExternalOperationError)
		s.auctionListings.Fail(ctx, err, "discover: list auctions")
		return
	}
	s.auctionListings.Ok(ctx)
	auctions = s.validAuctions(ctx, auctions)
	observability.Log(ctx).V(1).Info("discovered auctions", "count", len(auctions))

	// Rebuild coverage from the live API before deciding, so out-of-band offers count and we don't double-offer.
	offersComplete := s.reconcileOffers(ctx, s.targets)

	offerings := make([]*adapterOffering, 0, len(s.targets))
	liquidityReadsFailed := 0
	for _, t := range s.targets {
		st, lerr := s.reader.liquidityAndExposure(ctx, t.Adapter)
		if lerr != nil {
			liquidityReadsFailed++
			s.exposureReads.For(t.Adapter.Hex()).Fail(ctx, lerr, "offer: liquidity/exposure", "adapter", t.Adapter.Hex())
			continue
		}
		s.exposureReads.For(t.Adapter.Hex()).Ok(ctx)
		s.offers.dropFunded(t.Adapter, st.requests)
		observability.Log(ctx).V(1).Info("adapter liquidity",
			"adapter", t.Adapter.Hex(), "fundable", st.fundable.String(), "openRequests", st.openCount,
			"maxAssets", st.maxAssets.String(), "minAssets", st.minAssets.String(),
			"minYieldPpm", st.minYieldPpm.String())
		offerings = append(offerings, &adapterOffering{target: t, st: st})
	}
	now := time.Now()
	s.offers.pruneExpired(now)
	s.observeTargetDerivedState(threeFStateOffers, len(s.offers.liveEntries(now)), offersComplete)
	refreshOutcome := observability.ExternalOperationSuccess
	switch {
	case len(offerings) == 0 && len(s.targets) != 0:
		refreshOutcome = observability.ExternalOperationError
	case !s.targetsAuthoritative || !offersComplete || liquidityReadsFailed != 0:
		refreshOutcome = observability.ExternalOperationDegraded
	}
	observeRefresh(refreshOutcome)
	switch {
	case len(offerings) == 0:
		observability.Decline(ctx, "offer_skipped",
			fmt.Sprintf("no adapter snapshot: %d of %d liquidity reads failed", liquidityReadsFailed, len(s.targets)))
		return
	case !offersComplete:
		// Incomplete live commitments cannot safely authorize another offer.
		observability.Decline(ctx, "offer_skipped", "offer reconcile incomplete: a listing failed or an offer field was malformed")
		return
	}
	input := s.buildOfferInput(ctx, auctions, offerings, now)
	if len(input.Auctions) == 0 {
		observability.Decline(ctx, "offer_skipped", fmt.Sprintf("none of %d listed auctions is offerable", len(auctions)))
		return
	}
	out, err := s.decideOffers(ctx, input)
	if err != nil {
		passErr = err
		observability.Log(ctx).Error(err, "offer: strategy")
		return
	}
	// minYieldByAdapter lets the submission loop validate EVERY strategy's offers (default and webhook),
	// not just the default strategy's pricing, against the adapter's exact on-chain minYieldPerRequest.
	minYieldByAdapter := make(map[common.Address]*big.Int, len(offerings))
	for _, o := range offerings {
		minYieldByAdapter[o.target.Adapter] = o.st.minYieldPpm
	}

	// Liquidity comes back before it is given out, in this one pass. The strategy sized an adapter's
	// other offers as if its cancels and smaller re-posts succeed, so when one fails that adapter
	// gets nothing more this pass.
	failed := make(map[common.Address]string)
	for _, cancel := range out.Cancels {
		if err := s.cancelOffer(ctx, cancel); err != nil {
			failed[cancel.Maker] = cmp.Or(failed[cancel.Maker], fmt.Sprintf("cancel on auction %d failed: %v", cancel.AuctionID, err))
		}
	}
	shrinks := func(offer types.OfferExecution) bool {
		held, ok := s.offers.offers[offerKey{offer.Maker, offer.AuctionID}]
		return ok && held.open && held.principal != nil && offer.Principal != nil && offer.Principal.Cmp(held.principal) < 0
	}
	slices.SortStableFunc(out.Offers, func(a, b types.OfferExecution) int {
		switch first, second := shrinks(a), shrinks(b); {
		case first == second:
			return 0
		case first:
			return -1
		}
		return 1
	})
	auctionByID := auctionViewsByID(auctions)
	for _, offer := range out.Offers {
		smaller := shrinks(offer)
		if why := failed[offer.Maker]; why != "" && !smaller {
			reason := fmt.Sprintf("auction %d: adapter %s was sized on liquidity it did not get back: %s", offer.AuctionID, offer.Maker.Hex(), why)
			observability.Log(ctx).Info("offer skipped", "auctionId", offer.AuctionID, "adapter", offer.Maker.Hex(), "reason", reason)
			observability.Decline(ctx, "offer_skipped", reason)
			continue
		}
		submitted, stop := s.offerOnAuction(ctx, offer, auctionByID, minYieldByAdapter)
		if stop {
			observability.Log(ctx).V(1).Info("stopping offer submission: transaction lane no longer ready")
			return
		}
		if smaller && !submitted {
			failed[offer.Maker] = cmp.Or(failed[offer.Maker], fmt.Sprintf("smaller re-post on auction %d was not submitted", offer.AuctionID))
		}
	}
}

// buildOfferInput is the auction-view stage: it converts this pass's auctions and adapter snapshots
// into the strategy request. 3F lists every auction in one response, so the views are built for the
// whole batch under a single span rather than one per auction.
func (s *Solver) buildOfferInput(
	ctx context.Context, auctions []threef.AuctionDto, offerings []*adapterOffering, now time.Time,
) types.OfferInput {
	ctx, end := tracer.Start(ctx, "3f.auction.view")
	defer end(nil) // a pure conversion; auctions it drops are declines, not failures

	input, skips := buildStrategyInput(auctions, offerings, s.offers, now)
	declineSkips(ctx, "auction_skipped", "auctions not offerable", skips)
	return input
}

// decideOffers is the strategy stage. 3F decides for every auction in one call, so this span is a
// sibling of the per-auction spans rather than a child of one.
func (s *Solver) decideOffers(ctx context.Context, input types.OfferInput) (out types.OfferOutput, err error) {
	ctx, end := tracer.Start(ctx, "3f.offer.decide", observability.AttrStrategy.String(s.strategyName()))
	defer func() { end(err) }()

	out, err = s.strategy.DecideOffers(ctx, input)
	if err != nil {
		return out, err
	}
	if len(out.Offers) == 0 && len(out.Skips) == 0 {
		observability.Decline(ctx, "offer_declined", "strategy returned no offers")
	}
	declineSkips(ctx, "offer_declined", "strategy skipped offers", out.Skips)
	return out, nil
}

// declineSkips puts the count and first reason on the span decline, so the cause survives with debug
// logging off, and, only when debug is on, logs one bounded summary line for the pass.
func declineSkips(ctx context.Context, decision, msg string, skips []types.OfferSkip) {
	if len(skips) == 0 {
		return
	}
	observability.Decline(ctx, decision, fmt.Sprintf("%s: %d skipped, first %s", msg, len(skips), skips[0]))
	debug := observability.Log(ctx).V(1)
	if !debug.Enabled() {
		return
	}
	reasons := make([]string, len(skips))
	for i, skip := range skips {
		reasons[i] = skip.String()
	}
	checks, examples := observability.SummarizeReasons(reasons, observability.MaxReasonExamples)
	debug.Info(msg, "decision", decision, "skipped", len(skips), "checks", checks, "examples", examples)
}

// offerOnAuction validates, signs and submits one strategy offer under its own auction span. A true
// stop means the transaction lane went busy mid-pass, so the rest of the plan is stale.
func (s *Solver) offerOnAuction(
	ctx context.Context,
	offer types.OfferExecution,
	auctionByID map[int64]auctionView,
	minYieldByAdapter map[common.Address]*big.Int,
) (submitted, stop bool) {
	var err error
	ctx, end := tracer.Start(ctx, "3f.auction",
		observability.AttrAuctionID.Int64(offer.AuctionID),
		observability.AttrAdapter.String(offer.Maker.Hex()),
		observability.AttrRequestAddress.String(offer.Request.Hex()),
	)
	defer func() { end(err) }()

	av, ok := auctionByID[offer.AuctionID]
	if !ok {
		err = errors.Errorf("auction %d not found", offer.AuctionID)
		observability.Log(ctx).Error(err, "offer: build")
		return false, false
	}
	floor, known := minYieldByAdapter[offer.Maker]
	if !known {
		err = errors.Errorf("offer for adapter %s absent from this pass's snapshot", offer.Maker.Hex())
		observability.Log(ctx).Error(err, "offer: unknown maker; skipping", "auctionId", offer.AuctionID)
		return false, false
	}
	maxRate, rateOk := av.maxRateBps()
	basis, basisOk := av.rateBasisSeconds()
	if !rateOk || !basisOk {
		err = errors.Errorf("auction %d has no resolved maxRate or rateBasisSeconds", offer.AuctionID)
		observability.Log(ctx).Error(err, "offer: unbiddable auction; skipping", "adapter", offer.Maker.Hex())
		return false, false
	}
	// Backstop for all strategies: the offer must clear the on-chain floor and stay under the auction
	// max rate, or it reverts (FAILED) / is rejected (NOT_ACCEPTED). Also guards nil/invalid amounts.
	if err = types.ValidateYield(offer.ExpectedReturn, offer.Principal, floor, maxRate, basis); err != nil {
		observability.Log(ctx).Error(err, "offer: yield out of bounds; skipping",
			"auctionId", offer.AuctionID, "adapter", offer.Maker.Hex())
		return false, false
	}
	dto, err := s.buildSignedOffer(ctx, av, offer)
	if err != nil {
		observability.Log(ctx).Error(err, "offer: build", "auctionId", offer.AuctionID, "adapter", offer.Maker.Hex())
		return false, false
	}
	sent, err := s.submitOfferIfLaneReady(ctx, dto)
	if !sent {
		return false, true // an expected skip, declined on the submit stage; err is nil here
	}
	if err != nil {
		s.observeOfferSubmission("error")
		observability.Log(ctx).Error(err, "offer: submit", "auctionId", offer.AuctionID, "adapter", offer.Maker.Hex())
		return false, false
	}
	s.rememberOffer(ctx, offer, dto)
	s.observeOfferSubmission("success")
	// No local record: the next reconcile re-lists this offer from the API (the poll is authoritative).
	observability.Log(ctx).Info("offer submitted", "auctionId", offer.AuctionID, "adapter", offer.Maker.Hex(),
		"request", offer.Request.Hex(), "principal", offer.Principal.String(), "expectedReturn", dto.ExpectedReturn)
	return true, false
}

// cancelOffer withdraws the open offer a strategy gave up and reports whether 3F confirmed it. The
// offer cache is left as it is: the next reconcile lists the offer cancelled.
func (s *Solver) cancelOffer(ctx context.Context, cancel types.OfferCancel) (err error) {
	ctx, end := tracer.Start(ctx, "3f.offer.cancel",
		observability.AttrAuctionID.Int64(cancel.AuctionID),
		observability.AttrAdapter.String(cancel.Maker.Hex()),
	)
	defer func() { end(err) }()

	held, ok := s.offers.offers[offerKey{cancel.Maker, cancel.AuctionID}]
	if !ok || !held.open || held.id <= 0 {
		err = errors.Errorf("no open offer of adapter %s on auction %d to cancel", cancel.Maker.Hex(), cancel.AuctionID)
		observability.Log(ctx).Error(err, "offer: cancel")
		return err
	}
	if err = s.api.cancelOffer(ctx, cancel.Maker, held.id); err != nil {
		observability.Log(ctx).Error(err, "offer: cancel", "auctionId", cancel.AuctionID, "adapter", cancel.Maker.Hex(), "offerId", held.id)
		return err
	}
	observability.Log(ctx).Info("offer cancelled", "auctionId", cancel.AuctionID, "adapter", cancel.Maker.Hex(),
		"offerId", held.id, "principal", held.principal.String(), "reason", cancel.Reason)
	return nil
}

// rememberOffer keeps this auction's span reachable from the two places the offer resurfaces: the
// on-chain settlement, which only knows (adapter, Request), and the API's offer listing, which only
// knows (adapter, auction). The offer's maker is the adapter. Both keys expire with the offer plus slack (spec §12).
func (s *Solver) rememberOffer(ctx context.Context, offer types.OfferExecution, dto threef.CreateOfferDto) {
	ttl := offerLinkTTLSlack
	if expiration, err := parseUnixTime(dto.Expiration); err == nil {
		ttl = time.Until(expiration) + offerLinkTTLSlack
	}
	s.links.Remember(ctx, requestLinkKey(offer.Maker, offer.Request), ttl)
	s.links.Remember(ctx, auctionLinkKey(offer.Maker, offer.AuctionID), ttl)
}

// canCreateOffer fails closed when construction omitted the shared lane dependency. The registered
// factory always wires txmanager.LaneReady; keeping the nil case closed avoids accidental commitments
// from alternate construction paths.
func (s *Solver) canCreateOffer() bool {
	return s.laneReady != nil && s.laneReady()
}

// submitOfferIfLaneReady performs the final lane-state check immediately before the external API
// call. Discovery and strategy work can span RPC/HTTP calls, so the lane may become busy after the pass's
// entry check. A false submitted result tells the caller to abandon the remaining stale plan.
func (s *Solver) submitOfferIfLaneReady(
	ctx context.Context, dto threef.CreateOfferDto,
) (submitted bool, err error) {
	ctx, end := tracer.Start(ctx, "3f.offer.submit")
	defer func() { end(err) }()

	if !s.canCreateOffer() {
		observability.Decline(ctx, "offer_skipped", "transaction lane no longer ready")
		return false, nil
	}
	return true, s.api.createOffer(ctx, dto)
}

// reconcile reports each adapter's live open-position set — a stateless health/observability tick.
func (s *Solver) reconcile(ctx context.Context) {
	timer := observability.StartOperation(s.operations.activeRequestRefresh)
	totalOpen := 0
	complete := true
	successfulReads := 0
	for _, t := range s.targets {
		st, err := s.reader.liquidityAndExposure(ctx, t.Adapter)
		if err != nil {
			complete = false
			s.exposureReads.For(t.Adapter.Hex()).Fail(ctx, err, "reconcile", "adapter", t.Adapter.Hex())
			continue
		}
		s.exposureReads.For(t.Adapter.Hex()).Ok(ctx)
		successfulReads++
		totalOpen += st.openCount
		observability.Log(ctx).Info("reconcile", "adapter", t.Adapter.Hex(),
			"openRequests", st.openCount, "fundable", st.fundable.String())
	}
	s.observeTargetDerivedState(threeFStateActiveRequests, totalOpen, complete)
	outcome := observability.ExternalOperationSuccess
	switch {
	case len(s.targets) != 0 && successfulReads == 0:
		outcome = observability.ExternalOperationError
	case !s.targetsAuthoritative || !complete:
		outcome = observability.ExternalOperationDegraded
	}
	timer.Finish(ctx, outcome)
}

// nextNonce returns a strictly-increasing offer nonce.
func (s *Solver) nextNonce() uint64 {
	return s.nonceSeq.Add(1)
}

// refreshTargetsAndHydrate discovers adapters and installs the currently safe target subset.
// Whole-batch errors leave the last-known-good targets untouched; an empty discovery is authoritative.
func (s *Solver) refreshTargetsAndHydrate(ctx context.Context) error {
	added, err := s.refreshTargets(ctx)
	if err != nil {
		return err
	}
	s.reconcileOffers(ctx, added) // hydrate only; the next full reconcile publishes metrics
	return nil
}

func (s *Solver) refreshTargets(ctx context.Context) ([]Target, error) {
	timer := observability.StartOperation(s.operations.targetRefresh)
	refreshOutcome := observability.ExternalOperationError
	defer func() { timer.Finish(ctx, refreshOutcome) }()
	// Until this pass proves otherwise, derived observations cannot claim complete target coverage.
	// Whole-batch failures retain the safe runtime snapshot but must also retain metric freshness.
	s.targetsAuthoritative = false

	var adapters []common.Address
	if s.cfg.Targets != nil {
		adapters = make([]common.Address, len(s.cfg.Targets))
		for i := range s.cfg.Targets {
			adapters[i] = s.cfg.Targets[i].Adapter
		}
	} else {
		var err error
		adapters, err = s.reader.factoryAdapters(ctx, s.cfg.AdapterFactory)
		if err != nil {
			return nil, err
		}
	}
	adapters = deduplicateAdapters(adapters)
	if len(adapters) == 0 {
		s.installTargets(nil)
		s.targetsAuthoritative = true
		s.observeState(threeFStateTargets, 0)
		refreshOutcome = observability.ExternalOperationSuccess
		return nil, nil
	}

	resolved, err := s.reader.resolveAdapters(ctx, adapters, s.probe)
	if err != nil {
		return nil, err
	}
	previous := make(map[common.Address]struct{}, len(s.targets))
	for _, target := range s.targets {
		previous[target.Adapter] = struct{}{}
	}

	kept := make([]Target, 0, len(adapters))
	added := make([]Target, 0, len(adapters))
	resolutionComplete := true
	for i, adapterAddr := range adapters {
		r := resolved[i]
		if r.err != nil {
			if errors.Is(r.err, errAdapterUnconfigured) {
				observability.Log(ctx).V(1).Info("skipping adapter: not configured on-chain",
					"adapter", adapterAddr.Hex(), "reason", r.err.Error())
			} else {
				resolutionComplete = false
				observability.Log(ctx).Error(r.err, "skipping adapter: resolution failed", "adapter", adapterAddr.Hex())
			}
			continue
		}
		if !r.authorized {
			observability.Log(ctx).Info("skipping adapter: solver is not an authorized offer signer",
				"adapter", adapterAddr.Hex(),
				"signer", s.signerAddr.Hex(),
				"offerSigner", r.signer.Hex(),
				"reason", r.unauthorized)
			continue
		}
		target := Target{Adapter: adapterAddr, Vault: r.vault, Collateral: r.collateral}
		kept = append(kept, target)
		if _, ok := previous[adapterAddr]; !ok {
			added = append(added, target)
		}
		observability.Log(ctx).Info("resolved target",
			"adapter", adapterAddr.Hex(), "vault", r.vault.Hex(), "collateral", r.collateral.Hex())
	}

	s.installTargets(kept)
	s.targetsAuthoritative = resolutionComplete
	if resolutionComplete {
		refreshOutcome = observability.ExternalOperationSuccess
	} else {
		refreshOutcome = observability.ExternalOperationDegraded
	}
	if s.targetsAuthoritative {
		s.observeState(threeFStateTargets, len(kept))
	}
	return added, nil
}

// installTargets applies the currently safe target subset to the offer tracker and runtime snapshot.
// The caller publishes observation metrics separately and only for a complete resolution pass; a
// partial pass still fails closed operationally without making its uncertain count look fresh.
func (s *Solver) installTargets(targets []Target) {
	active := make(map[common.Address]struct{}, len(targets))
	for _, target := range targets {
		active[target.Adapter] = struct{}{}
	}
	s.offers.retainAdapters(active)
	s.targets = targets
}

// validAuctions drops auctions missing a field the solver acts on. The generated client tolerates a
// dropped field by zero-valuing it, so this is where such a schema change becomes visible.
func (s *Solver) validAuctions(ctx context.Context, auctions []threef.AuctionDto) []threef.AuctionDto {
	log := observability.Log(ctx)
	kept := make([]threef.AuctionDto, 0, len(auctions))
	for _, a := range auctions {
		var missing string
		switch {
		case a.Id <= 0:
			missing = "id"
		case strings.TrimSpace(a.Status) == "":
			missing = "status"
		case !common.IsHexAddress(a.RequestId):
			missing = "requestId"
		case threefrates.SolveStartMalformed(a.GetSolveStartTime()):
			log.Error(errors.Errorf("solve start %q is not an RFC 3339 time", a.GetSolveStartTime()),
				"discover: skipping auction; an open offer on it is left as listed", "auctionId", a.Id)
			continue
		default:
			kept = append(kept, a)
			continue
		}
		log.Error(errRequiredFieldMissing, "discover: skipping auction",
			"field", missing, "auctionId", a.Id, "requestId", a.RequestId, "status", a.Status)
	}
	return kept
}
