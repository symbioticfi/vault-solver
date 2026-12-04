package main

import (
	"context"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/go-errors/errors"
	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/cobra"
	merkletransaction "github.com/symbioticfi/merkle-executor/sdk/transaction"
	"golang.org/x/sync/errgroup"

	"github.com/symbioticfi/vault-solver/internal/chain"
	"github.com/symbioticfi/vault-solver/internal/config"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/signer"
	"github.com/symbioticfi/vault-solver/internal/solver"
	"github.com/symbioticfi/vault-solver/internal/txmanager"
	"github.com/symbioticfi/vault-solver/internal/version"
)

func newRunCmd() *cobra.Command {
	var (
		configPath string
		debug      bool
	)
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the solver against the configured vaults",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// The flag overrides observability.debug from config only when explicitly passed.
			return runBot(cmd.Context(), configPath, debug, cmd.Flags().Changed("debug"))
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "path to the YAML config file (required)")
	cmd.Flags().BoolVar(&debug, "debug", false, "enable debug logging (overrides observability.debug)")
	_ = cmd.MarkFlagRequired("config")
	return cmd
}

// runBot wires the dependency graph and runs the selected solver until ctx is cancelled. The log
// level is resolved from config, overridden by the --debug flag when it was explicitly set.
func runBot(ctx context.Context, configPath string, debugFlag, debugFlagSet bool) (err error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return err
	}

	debug := cfg.Observability.Debug
	if debugFlagSet {
		debug = debugFlag
	}
	solverNames := make([]string, len(cfg.Solvers))
	for i, s := range cfg.Solvers {
		solverNames[i] = s.Name
	}

	log, syncLog := observability.NewLogger(debug)
	defer syncLog()

	shutdownTracing, tracingEnabled := observability.NewTracing(ctx, observability.Tracing{
		Version: version.Version,
		Commit:  version.Commit,
		Solvers: solverNames,
		ChainID: cfg.Chain.ChainID,
	}, log)
	defer func() { //nolint:contextcheck // fresh context on purpose: ctx is cancelled during shutdown and the flush must still run
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTracing(flushCtx); err != nil {
			log.Info("tracing shutdown incomplete", "err", err.Error())
		}
	}()

	// With one solver per process (the deployed shape), stamp every line, shared components such as
	// txmanager included, with the integration it serves. With several, each solver's own logger is
	// stamped below instead, and shared components attribute work through the request label.
	if len(solverNames) == 1 {
		log = log.WithValues("solver", solverNames[0])
	}
	// Everything downstream logs through observability.Log(ctx), which stamps the trace ids on this
	// logger. The default covers the few paths that hold no context of ours.
	observability.SetDefaultLogger(log)
	ctx = observability.WithLogger(ctx, log)
	log.Info("vault-solver starting",
		"version", version.Version,
		"commit", version.Commit,
		"goVersion", version.GoVersion(),
		"solvers", solverNames,
		"debug", debug,
		"tracing", tracingEnabled,
	)

	// Observability first, so probes/metrics are live during the rest of startup.
	metrics, health := observability.NewMetrics()
	metrics.SetBuildInfo(version.Version, version.Commit)
	metrics.SetSolvers(solverNames)
	httpSrv := observability.NewHTTPServer(cfg.Observability.Addr, metrics)
	observabilityCtx, stopObservability := context.WithCancel(context.WithoutCancel(ctx))
	observabilityDone := make(chan struct{})
	go func() {
		defer close(observabilityDone)
		observability.ServeUntil(observabilityCtx, httpSrv, log)
	}()
	defer func() {
		stopObservability()
		<-observabilityDone
	}()
	log.Info("observability server listening", "addr", cfg.Observability.Addr)

	// Chain client. rpcUrl is primary; rpcFallbackUrls (if any) are tried in order on failure.
	// The native manager opens its optional write endpoint after solver selection.
	rpcMetrics, err := chain.NewRPCMetrics(metrics.Registerer())
	if err != nil {
		return err
	}
	rpcURLs := append([]string{cfg.Chain.RPCURL}, cfg.Chain.RPCFallbackURLs...)
	chainClient, err := chain.DialWithMetrics(
		ctx, rpcURLs, "", cfg.Chain.MulticallAddress,
		time.Duration(cfg.Chain.RPCAttemptTimeoutMs)*time.Millisecond, rpcMetrics,
	)
	if err != nil {
		return err
	}
	defer chainClient.Close()
	if got := chainClient.ChainID().Uint64(); got != cfg.Chain.ChainID {
		return errors.Errorf("chain id mismatch: rpc reports %d, config says %d", got, cfg.Chain.ChainID)
	}

	// Signer.
	sgnr, err := signer.FromConfig(cfg.Signer)
	if err != nil {
		return err
	}
	log.Info("signer ready", "address", sgnr.Address().Hex())

	// Transaction metrics carry the chain they are sent on, so alerts can tell chains apart.
	chainMetrics := prometheus.WrapRegistererWith(prometheus.Labels{"chain_id": chainClient.ChainID().String()}, metrics.Registerer())
	// Shared, nonce-serialized transaction sender.
	txMetrics, err := txmanager.NewMetrics(chainMetrics)
	if err != nil {
		return err
	}
	nativeChain := *chainClient
	txm := txmanager.NewWithMetrics(&nativeChain, sgnr, chainClient.ChainID(), txmanager.Config{
		Confirmations:        cfg.TxManager.Confirmations,
		MaxFeeGwei:           cfg.TxManager.MaxFeeGwei,
		BroadcastTimeout:     time.Duration(cfg.TxManager.BroadcastTimeoutMs) * time.Millisecond,
		AccountPollInterval:  time.Duration(cfg.TxManager.AccountPollIntervalMs) * time.Millisecond,
		ReplacementInterval:  time.Duration(cfg.TxManager.ReplacementIntervalMs) * time.Millisecond,
		PendingTimeout:       time.Duration(cfg.TxManager.PendingTimeoutMs) * time.Millisecond,
		LateReceiptTimeout:   time.Duration(cfg.TxManager.LateReceiptTimeoutMs) * time.Millisecond,
		LateReceiptMaxHashes: cfg.TxManager.LateReceiptMaxHashes,
		ShutdownTimeout:      time.Duration(cfg.TxManager.ShutdownTimeoutMs) * time.Millisecond,
		Horizon:              horizonConfig(cfg.TxManager.Horizon),
	}, txMetrics, log)
	merkleSigner := &signer.ObservedTxSigner{Signer: sgnr}
	merkleTransactions := sync.OnceValues(func() (*merkletransaction.Manager, error) {
		authKey := os.Getenv(cfg.Chain.BundleAuthKeyEnv)
		if (len(cfg.Chain.BundleRelayURLs) != 0 || cfg.Chain.BundleRelayURLs == nil && cfg.Chain.ChainID == 1) && cfg.Chain.BundleAuthKeyEnv != "" && authKey == "" {
			return nil, errors.Errorf("bundle authentication key %s is empty", cfg.Chain.BundleAuthKeyEnv)
		}
		bundles, err := merkletransaction.NewBundleRouter(cfg.Chain.ChainID, cfg.Chain.BundleRelayURLs, authKey)
		if err != nil {
			return nil, err
		}
		if cfg.Chain.ChainID == 1 && bundles == nil {
			return nil, errors.New("Ethereum mainnet Merkle sending requires a bundle route")
		}
		manager, err := merkletransaction.New(chainClient, merkleSigner, chainClient.ChainID(), merkletransaction.Config{
			Confirmations:       cfg.TxManager.Confirmations,
			MaxFeeGwei:          cfg.TxManager.MaxFeeGwei,
			MaxGas:              cfg.TxManager.MaxGas,
			ReplacementInterval: time.Duration(cfg.TxManager.ReplacementIntervalMs) * time.Millisecond,
			ShutdownTimeout:     time.Duration(cfg.TxManager.ShutdownTimeoutMs) * time.Millisecond,
			BundleRouter:        bundles,
		}, log)
		if err != nil {
			return nil, errors.Errorf("configure Merkle transaction manager: %w", err)
		}
		return manager, nil
	})
	runCtx, reportFatal := context.WithCancelCause(ctx)
	defer reportFatal(nil)

	// Native solvers share txManager; Merkle factories explicitly request the SDK manager.
	deps := solver.Deps{
		Chain: chainClient, TxManager: txm, MerkleTxManager: merkleTransactions, MaxGas: cfg.TxManager.MaxGas, Signer: sgnr, Log: log, Metrics: metrics,
		ReportFatal: reportFatal, RegisterMerkleSignedTxHook: merkleSigner.Register,
	}
	solvers := make([]solver.Solver, 0, len(cfg.Solvers))
	solverLogs := make([]logr.Logger, 0, len(cfg.Solvers))
	// Registered before the sender drain defer: close persistent resources only
	// after accepted transaction lifecycles stop invoking callbacks.
	var closers []io.Closer
	defer func() { err = errors.Join(err, closeSolvers(closers)) }()
	requiresTxManager := false
	requiresMerkleTxManager := false
	for _, sc := range cfg.Solvers {
		solverDeps := deps
		if len(cfg.Solvers) > 1 {
			solverDeps.Log = log.WithValues("solver", sc.Name)
		}
		slv, err := solver.New(sc.Name, sc.Config, solverDeps)
		if err != nil {
			return err
		}
		if closer, ok := slv.(io.Closer); ok {
			closers = append(closers, closer)
		}
		solvers = append(solvers, slv)
		solverLogs = append(solverLogs, solverDeps.Log)
		requiresTxManager = requiresTxManager || solver.RequiresTxManager(slv)
		requiresMerkleTxManager = requiresMerkleTxManager || solver.RequiresMerkleTxManager(slv)
	}
	if requiresTxManager {
		if cfg.Chain.WriteRPCURL != "" {
			closeSender, err := nativeChain.SetWriteRPC(runCtx, cfg.Chain.WriteRPCURL, time.Duration(cfg.Chain.RPCAttemptTimeoutMs)*time.Millisecond, rpcMetrics)
			if err != nil {
				return err
			}
			defer closeSender()
		}
		if err := cfg.ValidateTxManager(); err != nil {
			return errors.Errorf("invalid config %q: %w", configPath, err)
		}
		if err := txm.ValidateFeeHeadroom(); err != nil {
			return errors.Errorf("invalid config %q: txManager: %w", configPath, err)
		}
		if err := txm.Initialize(runCtx); err != nil {
			return errors.Errorf("initialize tx manager: %w", err)
		}
	}

	var merkleTxm *merkletransaction.Manager
	if requiresMerkleTxManager {
		merkleTxm, err = merkleTransactions()
		if err != nil {
			return err
		}
		if err := cfg.ValidateTxManager(); err != nil {
			return errors.Errorf("invalid config %q: %w", configPath, err)
		}
		merkleMetrics, err := merkletransaction.NewMetrics(prometheus.WrapRegistererWithPrefix("solver_bot_merkle_", chainMetrics))
		if err != nil {
			return errors.Errorf("register Merkle transaction metrics: %w", err)
		}
		merkleTxm.Metrics = merkleMetrics
		if err := merkleTxm.Initialize(runCtx); err != nil {
			return errors.Errorf("initialize Merkle transaction manager: %w", err)
		}
	}

	var stopTx context.CancelFunc
	if requiresTxManager {
		// Accepted transactions outlive solver intake cancellation: solvers first stop admitting
		// work and drain their pending results, then this detached context stops the shared manager.
		txCtx, cancelTx := context.WithCancel(context.WithoutCancel(runCtx))
		stopTx = cancelTx
		txDone := make(chan struct{})
		go func() {
			defer close(txDone)
			txm.Start(txCtx)
		}()
		defer func() {
			stopTx()
			<-txDone
		}()
	}

	// Run all solvers concurrently. The first fatal error cancels the rest; ctx cancellation is a
	// clean shutdown (solver.Run maps context.Canceled to nil).
	var shutdownPreparationTimeout time.Duration
	for _, slv := range solvers {
		if preparer, ok := slv.(solver.ShutdownPreparer); ok {
			shutdownPreparationTimeout = max(
				shutdownPreparationTimeout,
				preparer.ShutdownPreparationTimeout(),
			)
		}
	}
	g, gctx := errgroup.WithContext(runCtx)
	if requiresMerkleTxManager {
		done := make(chan struct{})
		go func() { defer close(done); merkleTxm.Start(gctx) }()
		defer func() { <-done }()
	}
	var background sync.WaitGroup
	if requiresMerkleTxManager && !requiresTxManager {
		background.Go(func() { txm.MonitorAccount(gctx) })
	}
	var laneStateChanged <-chan struct{}
	laneAvailable := func() bool { return true }
	unsubscribe := func() {}
	if requiresTxManager {
		laneStateChanged, unsubscribe = txm.SubscribeLaneState()
		laneAvailable = txm.Available
	}
	background.Go(func() {
		if requiresMerkleTxManager {
			watchMerkleReadiness(gctx, merkleTxm.Ready, health.SetReady)
			return
		}
		defer unsubscribe()
		// Subscribe before reading current availability, so initialization cannot complete between a
		// stale snapshot and subscription. Cancellation drops readiness for every solver.
		watchReadiness(gctx, laneStateChanged, laneAvailable, health.SetReady)
	})
	for i, slv := range solvers {
		g.Go(func() error { return solver.Run(gctx, slv, solverLogs[i]) })
	}

	var (
		solversDone      chan struct{}
		drainMonitorDone chan struct{}
	)
	if requiresTxManager {
		solversDone = make(chan struct{})
		drainMonitorDone = make(chan struct{})
		// The finite shutdown budget covers solver preparation, one pending-timeout window, and one
		// replacement interval. It bounds how long the process waits before stopping txmanager;
		// txmanager then applies its own configured lifecycle drain timeout.
		shutdownTimeout := shutdownPreparationTimeout + time.Duration(
			cfg.TxManager.PendingTimeoutMs+cfg.TxManager.ReplacementIntervalMs,
		)*time.Millisecond
		go func() {
			defer close(drainMonitorDone)
			monitorTransactionDrain(gctx.Done(), solversDone, shutdownTimeout, func() {
				log.Info("solver shutdown timed out; stopping tx manager", "timeout", shutdownTimeout.String())
				stopTx()
			})
		}()
	}
	err = g.Wait()
	if requiresTxManager {
		close(solversDone)
		<-drainMonitorDone
	}
	background.Wait()
	if err == nil {
		if cause := context.Cause(runCtx); cause != nil && !errors.Is(cause, context.Canceled) {
			return cause
		}
	}
	return err
}

func watchReadiness(
	ctx context.Context,
	laneStateChanged <-chan struct{},
	laneAvailable func() bool,
	setReady func(bool),
) {
	for {
		if ctx.Err() != nil {
			setReady(false)
			return
		}
		setReady(laneAvailable())
		select {
		case <-laneStateChanged:
		case <-ctx.Done():
		}
	}
}

func watchMerkleReadiness(ctx context.Context, ready func() bool, setReady func(bool)) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			setReady(false)
			return
		}
		setReady(ready())
		select {
		case <-ticker.C:
		case <-ctx.Done():
		}
	}
}

func monitorTransactionDrain(
	shutdown <-chan struct{},
	solversDone <-chan struct{},
	timeout time.Duration,
	onTimeout func(),
) {
	select {
	case <-shutdown:
	case <-solversDone:
		return
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-timer.C:
		onTimeout()
	case <-solversDone:
	}
}

// The transaction manager estimates gas against the next block through the chain client; without
// this method it silently falls back to latest-state estimates.
var _ txmanager.NextBlockGasEstimator = (*chain.Client)(nil)

func horizonConfig(c config.HorizonFeeConfig) txmanager.HorizonConfig {
	return txmanager.HorizonConfig{
		MaxBlocks:                 c.MaxBlocks,
		BlockTime:                 time.Duration(c.BlockTimeMs) * time.Millisecond,
		TipFloorGwei:              c.TipFloorGwei,
		FullBlockTipGwei:          c.FullBlockTipGwei,
		CongestedTipFloorGwei:     c.CongestedTipFloorGwei,
		CongestedTipCapGwei:       c.CongestedTipCapGwei,
		CongestedRewardBlocks:     c.CongestedRewardBlocks,
		CongestedRewardPercentile: c.CongestedRewardPercentile,
		EscalateAfterFullBlocks:   c.EscalateAfterFullBlocks,
		StallAfterBlocks:          c.StallAfterBlocks,
		GasHeadroomBps:            c.GasHeadroomBps,
		FallbackGasHeadroomBps:    c.FallbackGasHeadroomBps,
	}
}

func closeSolvers(closers []io.Closer) error {
	var failures []error
	for _, closer := range slices.Backward(closers) {
		if err := closer.Close(); err != nil {
			failures = append(failures, errors.Errorf("close solver resources: %w", err))
		}
	}
	return errors.Join(failures...)
}
