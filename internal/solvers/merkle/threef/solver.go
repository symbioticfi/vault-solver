// Package threef submits native 3F PUSH offers and executes guarded Merkle mints.
package threef

import (
	"context"
	"math/big"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"

	"github.com/go-errors/errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/symbioticfi/merkle-executor/sdk/keeper"
	"github.com/symbioticfi/merkle-executor/sdk/protocolio"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solver"
	"github.com/symbioticfi/vault-solver/internal/txmanager"
	"gopkg.in/yaml.v3"
)

const Name = "threef-merkle"

//nolint:gochecknoinits // Self-registration is the solver framework's plugin contract.
func init() { solver.Register(Name, factory) }

type Solver struct {
	keeper *keeper.Keeper
	offers *offerWorkflow
	// chains are the other chains the account bids on; empty runs Ethereum alone.
	chains []*chainOffers
	// senders are those chains' transaction managers, one each, started by Run.
	senders []*txmanager.Manager
}

func (s *Solver) Name() string                  { return Name }
func (*Solver) RequiresTxManager() bool         { return false }
func (s *Solver) RequiresMerkleTxManager() bool { return s.keeper.Mode == "send" }

func (s *Solver) Run(ctx context.Context) error {
	var sending sync.WaitGroup
	for _, sender := range s.senders {
		sending.Go(func() { sender.Start(ctx) })
	}
	// A relay accepted before shutdown is drained by its manager; wait for both.
	defer func() {
		for _, c := range s.chains {
			if c.remote.relayer != nil {
				c.remote.relayer.wait()
			}
		}
		sending.Wait()
	}()
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	var offers observability.Retries
	var mints *observability.Retries // nil in send mode, where a failure can be a submitted mint
	if s.keeper.Sender == nil {
		mints = &observability.Retries{}
	}
	passes := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		logMintIteration(ctx, s.tickMint(ctx), mints)

		changed := false
		if s.keeper.Sender == nil || !s.keeper.Sender.Busy() {
			run, cancel := context.WithTimeout(ctx, operationTimeout)
			var err error
			changed, err = s.tickOffers(run)
			cancel()
			switch {
			case err == nil:
				offers.Ok(ctx)
			case errors.Is(err, context.Canceled):
			case observability.IsRetryable(err):
				offers.Fail(ctx, err, "3f offer iteration failed")
			default:
				observability.Log(ctx).Error(err, "3f offer iteration failed")
			}
		}
		// A pass that changed offers is followed at once by another, which reads everything again:
		// it finishes what the first left for after its withdrawals, or finds nothing to do.
		if passes++; changed && passes < maxOfferPasses {
			continue
		}
		passes = 0
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *Solver) tickMint(ctx context.Context) (err error) {
	ctx, end := tracer.Start(ctx, "threef-merkle.mint.tick")
	defer func() { end(err) }()
	// The keeper's simulations and reads keep their RPC errors; name any revert once, here.
	return reverts.Explain(s.keeper.Tick(ctx))
}

// logMintIteration logs a keeper tick. Simulate mode passes retries, since nothing is sent and the
// next tick retries the whole plan; send mode passes nil and logs every failure at Error.
func logMintIteration(ctx context.Context, err error, retries *observability.Retries) {
	if err == nil {
		retries.Ok(ctx)
		return
	}
	if mintIterationWaiting(err) {
		if errors.Is(err, provider.ErrNotReady) {
			observability.Log(ctx).V(1).Info("3f mint iteration waiting", "reason", err)
		}
		return
	}
	retries.Fail(ctx, err, "3f mint iteration failed")
}

func mintIterationWaiting(err error) bool {
	// A keeper batch can join a pending transaction with an independent failure.
	// Every cause must be expected before lowering the whole error's severity.
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			if !mintIterationWaiting(cause) {
				return false
			}
		}
		return true
	}
	if cause := errors.Unwrap(err); cause != nil {
		return mintIterationWaiting(cause)
	}
	return errors.Is(err, provider.ErrNotReady) || errors.Is(err, context.Canceled)
}

func factory(raw yaml.Node, deps solver.Deps) (solver.Solver, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	if deps.Chain == nil || deps.Signer == nil || deps.MerkleTxManager == nil {
		return nil, errors.New("threef-merkle requires host chain, signer and process transaction manager")
	}
	manager, err := deps.MerkleTxManager()
	if err != nil {
		return nil, err
	}
	// The factory interface has no context; bound the complete startup observation.
	startup, cancel := context.WithTimeout(context.Background(), operationTimeout)
	defer cancel()
	address := common.HexToAddress(cfg.Executor)
	identity, err := recipes.DiscoverExecutors(startup, deps.Chain, []common.Address{address})
	if err != nil {
		return nil, errors.Errorf("3f executor identity discovery: %w", reverts.Explain(err))
	}
	target := identity[address]
	strategy := keeper.Strategy{Config: keeper.Config{Name: address.Hex(), Executor: address.Hex(), Account: target.Account.Hex(), Interval: pollInterval}}
	api, err := newClient(cfg.apiConfig())
	if err != nil {
		return nil, err
	}
	policy := common.HexToAddress(cfg.Policy)
	if err := verifyPolicyAccount(startup, deps.Chain, policy, target.Account, nil); err != nil {
		return nil, reverts.Explain(err)
	}
	runtime := &mintProvider{API: api, Chain: deps.Chain, Policy: policy}
	strategy.Providers = []keeper.Provider{runtime}
	source, err := cfg.Curator.PermissionSource(deps.Chain)
	if err != nil {
		return nil, err
	}
	// Every chain adds a fund and a mint recipe to the Ethereum mint's.
	planner := &keeper.Planner{PermissionSource: source, RecipeCache: recipes.NewRecipeCache(1+2*len(cfg.Chains), 16<<20), Chain: deps.Chain, ChainID: deps.Chain.ChainID(), Caller: target.Caller, Sender: deps.Signer.Address(), Confirmations: manager.Confirmations(), MaxGas: deps.MaxGas}
	k := &keeper.Keeper{Planner: &mintPlanning{Planner: planner, runtime: runtime, name: strategy.Config.Name}, Strategies: []keeper.Strategy{strategy}, Mode: cfg.Mode, OperationTimeout: operationTimeout, Log: deps.Log.WithName(Name)}
	if cfg.Mode == "send" {
		k.Sender = manager.Sender(Name)
	}
	bot := &offerBot{Client: api, Send: cfg.Mode == "send", ExpiryBuffer: cfg.offerExpiryBuffer, SolveLock: cfg.solveStartLock}
	workflow := &offerWorkflow{planner: planner, strategy: strategy, policy: policy, api: api, bot: bot}
	s := &Solver{keeper: k, offers: workflow}
	if len(cfg.Chains) == 0 {
		return s, nil
	}
	attested, err := newAttestationClient(cfg.AttestationURL)
	if err != nil {
		return nil, err
	}
	// Strategies are tried in order and one transaction goes out at a time: mints first, because
	// they have deadlines, then the bridges.
	var bridges []keeper.Strategy
	for _, chainCfg := range cfg.Chains {
		remote, sender, err := openChain(startup, cfg, chainCfg, deps, planner, target, attested)
		if err != nil {
			return nil, errors.Errorf("chain %d: %w", chainCfg.ChainID, reverts.Explain(err))
		}
		s.chains = append(s.chains, remote)
		if sender != nil {
			s.senders = append(s.senders, sender)
		}
		account, clock := target.Account.Hex(), time.Now
		k.Strategies = append(k.Strategies, keeper.Strategy{
			Config:    keeper.Config{Name: remote.mintExecutor.Hex(), Executor: remote.mintExecutor.Hex(), Account: account, Interval: pollInterval},
			Providers: []keeper.Provider{&chainMintProvider{chain: remote, scanWindow: chainCfg.depositScanWindow, now: clock}},
		})
		bridges = append(bridges, keeper.Strategy{
			Config:    keeper.Config{Name: remote.fundExecutor.Hex(), Executor: remote.fundExecutor.Hex(), Account: account, Interval: pollInterval},
			Providers: []keeper.Provider{&fundProvider{chain: remote, ethereum: workflow, cutoff: chainCfg.bridgeCutoff, now: clock, missed: make(map[common.Address]bool)}},
		})
	}
	k.Strategies = append(k.Strategies, bridges...)
	return s, nil
}

// openChain runs the startup checks for one configured chain and builds its runtime: the two
// recipes belong to the same account and caller as the Ethereum mint, they are the fund and mint
// recipes the solver knows how to drive, the chain is the one they describe, and 3F and the
// policy there know the manager as the maker.
func openChain(ctx context.Context, cfg config, chainCfg chainConfig, deps solver.Deps, planner *keeper.Planner, target recipes.ExecutorIdentity, attested attestations) (*chainOffers, *txmanager.Manager, error) {
	fundExecutor, mintExecutor := common.HexToAddress(chainCfg.FundExecutor), common.HexToAddress(chainCfg.MintExecutor)
	manager, policy := common.HexToAddress(chainCfg.Manager), common.HexToAddress(chainCfg.Policy)
	executors := []common.Address{fundExecutor, mintExecutor}
	identities, err := recipes.DiscoverExecutors(ctx, deps.Chain, executors)
	if err != nil {
		return nil, nil, errors.Errorf("executor identity discovery: %w", err)
	}
	for _, executor := range executors {
		if identity := identities[executor]; identity.Account != target.Account || identity.Caller != target.Caller {
			return nil, nil, errors.Errorf("executor %s serves account %s with caller %s, not account %s with caller %s as the Ethereum mint executor does",
				executor.Hex(), identity.Account.Hex(), identity.Caller.Hex(), target.Account.Hex(), target.Caller.Hex())
		}
	}
	prepared, err := recipes.DiscoverBatch(ctx, deps.Chain, executors, []common.Address{target.Account, target.Account}, target.Caller, recipes.PreparationOptions{ChainID: planner.ChainID, Cache: planner.RecipeCache})
	if err != nil {
		return nil, nil, errors.Errorf("recipe discovery: %w", err)
	}
	raw, err := planner.PermissionSource.PermissionTree(ctx, planner.ChainID, prepared[0].Snapshot)
	if err != nil {
		return nil, nil, errors.Errorf("permission tree: %w", err)
	}
	tree, err := recipes.DecodeTree(raw)
	if err != nil {
		return nil, nil, errors.Errorf("permission tree: %w", err)
	}
	fund, err := readFundRecipe(prepared[0].Recipe, tree, manager)
	if err != nil {
		return nil, nil, errors.Errorf("fund executor %s: %w", fundExecutor.Hex(), err)
	}
	mint, err := readMintRecipe(prepared[1].Recipe, tree, manager, policy)
	if err != nil {
		return nil, nil, errors.Errorf("mint executor %s: %w", mintExecutor.Hex(), err)
	}
	api, err := newClient(chainCfg.apiConfig(cfg))
	if err != nil {
		return nil, nil, err
	}
	if err := api.Identity(ctx, manager); err != nil {
		return nil, nil, errors.Errorf("3F maker check: %w", err)
	}
	var reg prometheus.Registerer
	if deps.Metrics != nil {
		reg = deps.Metrics.Registerer()
	}
	remote, sender, err := openRemoteChain(ctx, chainCfg, target.Account, fund, mint, deps.Chain, deps.Signer, attested, cfg.Mode == "send", reg, deps.Log.WithName(Name))
	if err != nil {
		return nil, nil, err
	}
	if err := verifyPolicyAccount(ctx, remote.client, policy, manager, nil); err != nil {
		return nil, nil, err
	}
	code, err := remote.client.CodeAt(ctx, common.HexToAddress(protocolio.StandardMulticall3), nil)
	if err != nil {
		return nil, nil, readFailure("remote Multicall3 code read", err)
	}
	if len(code) == 0 {
		return nil, nil, errors.New("remote chain has no Multicall3 code for policy simulation")
	}
	workflow := &offerWorkflow{
		planner: planner, policy: policy, api: api,
		bot: &offerBot{Client: api, Send: cfg.Mode == "send", ExpiryBuffer: cfg.offerExpiryBuffer, SolveLock: cfg.solveStartLock},
		eligible: func(ctx context.Context, _ provider.Reader, pin provider.Snapshot, market mintMarket, request common.Address, minimum *big.Int) error {
			return eligibleOnChain(ctx, remote.client, code, pin, market, request, minimum)
		},
	}
	return &chainOffers{remote: remote, workflow: workflow, token: fund.Token, fundExecutor: fundExecutor, mintExecutor: mintExecutor}, sender, nil
}
