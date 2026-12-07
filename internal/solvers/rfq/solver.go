// Package rfq implements the Symbiotic RFQ filler solver: it serves backend quote requests off the
// on-chain per-vault LiquidLane adapters, and fills won orders via the Executor contract. It
// self-registers with the solver framework via init(). See docs/RFQ-PLAN.md.
package rfq

import (
	"context"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/go-logr/logr"
	"github.com/symbioticfi/vault-solver/internal/chain"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/observability"
	merklerfq "github.com/symbioticfi/vault-solver/internal/solvers/merkle/rfq"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/kyberroute"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/lifiroute"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/strategies/types"
	"gopkg.in/yaml.v3"

	"github.com/symbioticfi/vault-solver/internal/solver"
	_ "github.com/symbioticfi/vault-solver/internal/solvers/rfq/strategies/default"
	_ "github.com/symbioticfi/vault-solver/internal/solvers/rfq/strategies/webhook"
)

const (
	// Name is the registry key that selects this solver from config.
	Name                       = "rfq-filler"
	quoteServerShutdownTimeout = 5 * time.Second
	orderPollOperation         = "order_poll"
)

//nolint:gochecknoinits // self-registration with the solver framework is the intended plugin pattern.
func init() {
	solver.Register(Name, factory)
}

// Solver is the RFQ filler strategy.
type Solver struct {
	cfg         *Config
	server      *server
	exec        *executionService
	merkle      *merklerfq.Solver
	log         logr.Logger
	reportFatal func(error)
}

func (s *Solver) RequiresTxManager() bool { return s.merkle == nil }
func (s *Solver) RequiresMerkleTxManager() bool {
	return s.merkle != nil && !s.cfg.QuoteOnly
}

func factory(raw yaml.Node, deps solver.Deps) (solver.Solver, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	var secret string
	if cfg.BackendSharedSecretEnv != "internal" {
		secret = os.Getenv(cfg.BackendSharedSecretEnv)
		if secret == "" {
			return nil, errors.Errorf("%s: backend shared secret env %q is empty", Name, cfg.BackendSharedSecretEnv)
		}
	}

	chainID := deps.Chain.ChainID().Int64()
	log := deps.Log.WithName(Name)
	st := newStore(time.Now)
	rdr := newReader(deps.Chain, log, cfg.LiquidityLens)
	quoteStrategy, err := newStrategy(cfg.Strategy)
	if err != nil {
		return nil, err
	}

	var metrics *rfqMetrics
	if deps.Metrics != nil {
		if metrics, err = newRFQMetrics(deps.Metrics.Registerer(), st, cfg.Strategy.Name); err != nil {
			return nil, err
		}
	}

	quotes, exec := buildServices(
		cfg, chainID, st, rdr, deps.TxManager, deps.TxManager.Available, quoteStrategy, log,
	)
	routing, timeout, err := configuredRouting(cfg, chainID)
	if err != nil {
		return nil, err
	}
	if routing != nil {
		quotes.routing, exec.routing = routing, routing
		if !cfg.QuoteOnly {
			from := deps.Signer.Address()
			exec.simulateFill = func(ctx context.Context, data []byte) error {
				ctx, cancel := context.WithTimeout(ctx, timeout)
				defer cancel()
				_, err := deps.Chain.CallContract(ctx, ethereum.CallMsg{From: from, To: &cfg.Executor, Data: data}, nil)
				return revertDecoder.Explain(err)
			}
		}
	}
	quotes.resolveRoute = rdr.cachedQuoteRoute
	exec.metrics = metrics
	if metrics != nil {
		exec.orderPollObserver = metrics.orderPollObserver
	}
	// One process-local map shared by both services: the server remembers each served quote's span,
	// the fill loop looks it up by quote id to link the two traces (spec §12).
	links := observability.NewSpanLinks()
	exec.links = links
	var merkle *merklerfq.Solver
	if len(cfg.RecipeExecutors) > 0 {
		merkle, err = merklerfq.New(cfg.merkleConfig(), deps, metrics.observeOrderPoll)
		if err != nil {
			return nil, err
		}
		quotes.reservations = func(_ string, inventory []solverInventory) liquidlane.CapacityReservations {
			return merkle.Reservations(inventory)
		}
		quotes.requireFullCoverage = true
		if cfg.QuoteOnly {
			quotes.laneAvailable = func() bool { return true }
		} else {
			quotes.laneAvailable = func() bool { return merkle.CanQuote(quotes.now()) }
		}
		quotes.resolveRoute = func(connector, rwa, asset common.Address, _ int) (common.Address, common.Address, bool) {
			return merkle.ResolveRoute(connector, rwa, asset)
		}
	}
	return &Solver{
		merkle: merkle,
		cfg:    cfg,
		exec:   exec,
		server: &server{
			sharedSecret: secret,
			quotes:       quotes,
			quoteTimeout: cfg.QuoteTimeout,
			metrics:      metrics,
			links:        links,
		},
		log:         log,
		reportFatal: deps.ReportFatal,
	}, nil
}

func configuredRouting(cfg *Config, chainID int64) (settlementRouting, time.Duration, error) {
	if cfg.KyberSwapRouting != nil {
		routing, err := kyberroute.New(cfg.KyberSwapRouting, cfg.Executor, chainID)
		if err != nil {
			return nil, 0, errors.Errorf("rfq kyberSwapRouting: %w", err)
		}
		return routing, time.Duration(cfg.KyberSwapRouting.TimeoutMS) * time.Millisecond, nil
	}
	if cfg.LIFIRouting != nil {
		routing, err := lifiroute.New(cfg.LIFIRouting, cfg.Executor, chainID)
		if err != nil {
			return nil, 0, errors.Errorf("rfq lifiRouting: %w", err)
		}
		return routing, time.Duration(cfg.LIFIRouting.TimeoutMS) * time.Millisecond, nil
	}
	return nil, 0, nil
}

// buildServices wires the quote and execution services from the parsed config and shared deps.
// Split from factory so the config → service wiring (notably the adapter whitelist reaching both
// services) is unit-testable without a chain client.
func buildServices(
	cfg *Config,
	chainID int64,
	st *store,
	rdr *reader,
	txm txSender,
	laneAvailable func() bool,
	quoteStrategy types.Strategy,
	log logr.Logger,
) (*quoteService, *executionService) {
	whitelist := buildAdapterWhitelist(cfg.restrictsToAdapters(), cfg.Adapters)

	var tokenMetadata *chain.Decimals
	if rdr != nil {
		tokenMetadata = rdr.ll.TokenMetadata()
	}
	quotes := &quoteService{
		tokenMetadata:    tokenMetadata,
		discountsEnabled: cfg.usesDiscounts(),
		chainID:          chainID,
		executor:         cfg.Executor,
		laneAvailable:    laneAvailable,
		reservations:     st.pendingReservations,
		whitelist:        whitelist,
		tokenPolicy:      cfg.TokenPolicy,
		minAmountsIn:     cfg.MinAmountsIn,
		strategy:         quoteStrategy,
		strategyName:     cfg.Strategy.Name,
		log:              log,
		now:              time.Now,
	}
	exec := &executionService{
		tokenMetadata:    tokenMetadata,
		chainID:          chainID,
		executor:         cfg.Executor,
		orderLimit:       cfg.OrderLimit,
		maxNonceRetries:  cfg.MaxNonceRetries,
		pollInterval:     cfg.PollInterval,
		vaults:           cfg.Adapters,
		whitelist:        whitelist,
		tokenPolicy:      cfg.TokenPolicy,
		discountsEnabled: cfg.usesDiscounts(),
		backend:          newBackendClient(cfg.BackendURL),
		store:            st,
		reader:           rdr,
		strategy:         quoteStrategy,
		strategyName:     cfg.Strategy.Name,
		txm:              txm,
		log:              log,
		now:              time.Now,
		inflight:         make(map[string]bool),
		submitWake:       make(chan struct{}, 1),
	}
	return quotes, exec
}

// Name identifies the solver.
func (s *Solver) Name() string { return Name }

func (s *Solver) ShutdownPreparationTimeout() time.Duration {
	return quoteServerShutdownTimeout
}

// Run serves the quote HTTP API until ctx is cancelled, then shuts it down gracefully, alongside the
// backend order-poll + fill loop. The filler is poll-only (no push/notify endpoint).
func (s *Solver) Run(ctx context.Context) error {
	if s.merkle != nil {
		if err := s.merkle.Initialize(ctx); err != nil {
			return errors.Errorf("rfq: initialize recipe executor: %w", err)
		}
	}
	// Resolve each configured adapter's vault + collateral once at startup (config carries only adapter
	// addresses; both are fixed for the adapter's lifetime) for quotes and recovery. Runs
	// before the poll loop and the quote server, so there's no concurrent reader of exec.vaults. A
	// transport failure or unresolved configured metadata aborts startup.
	if len(s.cfg.Adapters) > 0 {
		resolved, err := s.exec.reader.resolveVaults(ctx, s.cfg.Adapters)
		if err != nil {
			startupErr := errors.Errorf("rfq: resolve recovery vaults: %w", err)
			observability.Log(ctx).Error(startupErr, "adapter resolution failed",
				"solverMode", s.cfg.SolverMode, "executor", s.cfg.Executor.Hex(), "adapters", s.cfg.Adapters)
			return startupErr
		}
		s.exec.vaults = resolved
		s.exec.reader.setQuoteAdapters(resolved)
		if !s.cfg.QuoteOnly && s.cfg.SolverMode == solverModeExternal {
			if err := s.exec.reader.validateDirectAuthorization(ctx, s.cfg.Executor, resolved); err != nil {
				startupErr := errors.Errorf("rfq: validate direct authorization: %w", err)
				observability.Log(ctx).Error(startupErr, "external adapter authorization failed",
					"solverMode", s.cfg.SolverMode, "executor", s.cfg.Executor.Hex(), "adapters", s.cfg.Adapters)
				return startupErr
			}
		}
	}

	metadataCtx, stopMetadata := context.WithCancel(ctx)
	defer stopMetadata()

	var metadataTokens []common.Address
	for token := range s.cfg.TokenPolicy.SingleRouteTokens() {
		metadataTokens = append(metadataTokens, token)
	}
	for _, vault := range s.exec.vaults {
		metadataTokens = append(metadataTokens, vault.TokenOut)
	}
	s.server.quotes.tokenMetadata.WarmMetadataAsync(metadataCtx, metadataTokens, observability.Log(metadataCtx).WithValues("chainId", s.server.quotes.chainID))
	s.warmPairRoutes(metadataCtx)
	if s.merkle == nil && s.cfg.usesDiscounts() && len(s.cfg.Adapters) == 0 {
		if err := s.refreshNativeQuoteAdapters(metadataCtx); err != nil {
			return errors.Errorf("rfq: initialize quote accounts: %w", err)
		}
		cacheDone := make(chan struct{})
		go func() { defer close(cacheDone); s.refreshNativeQuoteAdaptersLoop(metadataCtx) }()
		defer func() { stopMetadata(); <-cacheDone }()
	}

	observability.Log(ctx).Info("starting",
		"listenAddr", s.cfg.ListenAddr,
		"executor", s.cfg.Executor.Hex(),
		"solverMode", s.cfg.SolverMode,
		"adapters", len(s.cfg.Adapters),
		"backendUrl", s.cfg.BackendURL,
	)

	// Handler contexts inherit the solver logger from here. Cancellation is deliberately dropped so
	// shutdown keeps draining in-flight quotes through Shutdown instead of cutting them off.
	handlerCtx := context.WithoutCancel(ctx)
	httpSrv := &http.Server{
		Addr:              s.cfg.ListenAddr,
		Handler:           s.server.handler(),
		BaseContext:       func(net.Listener) context.Context { return handlerCtx },
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	observability.Log(ctx).Info("quote server listening", "addr", s.cfg.ListenAddr)

	// Stop new polling on shutdown, but join the execution loop before returning. A txmanager Send
	// that reached admission still waits for the manager's terminal or bounded-shutdown result after
	// execCtx is cancelled, so this join preserves RFQ bookkeeping for already-accepted fills.
	execCtx, stopExec := context.WithCancel(ctx)
	execDone := make(chan struct{})
	go func() {
		defer close(execDone)
		if err := s.runExecution(execCtx); err != nil && execCtx.Err() == nil {
			errCh <- err
		}
	}()

	var runErr error
	select {
	case <-ctx.Done():
		runErr = ctx.Err()
	case err := <-errCh:
		runErr = errors.Errorf("rfq: solver failed: %w", err)
		if s.reportFatal != nil && ctx.Err() == nil {
			s.reportFatal(runErr)
		}
	}
	stopExec()

	// Use a fresh bounded context because shutdown may follow parent cancellation.
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), quoteServerShutdownTimeout)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		observability.Log(ctx).Error(err, "quote server graceful shutdown failed")
		if closeErr := httpSrv.Close(); closeErr != nil {
			observability.Log(ctx).Error(closeErr, "quote server forced shutdown failed")
		}
	}
	<-execDone
	return runErr
}

// runExecution keeps quote-only deployments out of the order journal and transaction path.
func (s *Solver) runExecution(ctx context.Context) error {
	if s.cfg.QuoteOnly {
		<-ctx.Done()
		return ctx.Err()
	}
	if s.merkle != nil {
		return s.merkle.Run(ctx)
	}
	s.exec.run(ctx)
	return ctx.Err()
}
