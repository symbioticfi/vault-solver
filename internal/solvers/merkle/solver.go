// Package merkle hosts the Merkle SDK using vault-solver's process transaction manager.
package merkle

import (
	"context"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/symbioticfi/merkle-executor/sdk/providers/aave"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"

	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/keeper"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/connector"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solver"
	"gopkg.in/yaml.v3"
)

const Name = "merkle"

// reverts names keeper reverts: the recipe executor, account and AccessManager are among its contracts.
var reverts = connector.RevertDecoder()

//nolint:gochecknoinits // Self-registration is the solver framework's plugin contract.
func init() { solver.Register(Name, factory) }

type Solver struct {
	keeper *keeper.Keeper
}

func (s *Solver) Name() string                  { return Name }
func (*Solver) RequiresTxManager() bool         { return false }
func (s *Solver) RequiresMerkleTxManager() bool { return s.keeper.Mode == "send" }

func (s *Solver) Run(ctx context.Context) error {
	ticker := time.NewTicker(defaultPollInterval)
	defer ticker.Stop()
	// Only simulate mode retries the whole plan; in send mode a failure can be a submitted transaction.
	var ticks *observability.Retries
	if s.keeper.Sender == nil {
		ticks = &observability.Retries{}
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.keeper.Tick(ctx); err == nil {
			ticks.Ok(ctx)
		} else if !errors.Is(err, context.Canceled) {
			ticks.Fail(ctx, reverts.Explain(err), "merkle workflow iteration failed")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
func factory(raw yaml.Node, deps solver.Deps) (solver.Solver, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	if deps.Chain == nil || deps.Signer == nil || deps.MerkleTxManager == nil {
		return nil, errors.New("merkle requires host chain, signer and process transaction manager")
	}
	manager, err := deps.MerkleTxManager()
	if err != nil {
		return nil, err
	}
	// The factory interface has no context; bound the complete startup observation.
	startup, cancel := context.WithTimeout(context.Background(), defaultOperationTimeout)
	defer cancel()
	targets := make([]common.Address, len(cfg.strategies))
	for i, strategy := range cfg.strategies {
		targets[i] = common.HexToAddress(strategy.Config.Executor)
	}
	identities, err := recipes.DiscoverExecutors(startup, deps.Chain, targets)
	if err != nil {
		return nil, errors.Errorf("merkle executor identity discovery: %w", err)
	}
	for i := range cfg.strategies {
		strategy := &cfg.strategies[i]
		identity := identities[common.HexToAddress(strategy.Config.Executor)]
		if identity.Caller != deps.Signer.Address() {
			return nil, errors.New("merkle executor caller differs from the process signer")
		}
		capacity, err := aave.New(deps.Chain)
		if err != nil {
			return nil, err
		}
		strategy.Providers = []keeper.Provider{capacity}
		strategy.Config.Account = identity.Account.Hex()
	}
	source, err := cfg.curator.PermissionSource(deps.Chain)
	if err != nil {
		return nil, err
	}
	planner := &keeper.Planner{PermissionSource: source, RecipeCache: recipes.NewRecipeCache(len(cfg.strategies), recipeCacheBytes), Chain: deps.Chain, ChainID: deps.Chain.ChainID(), Caller: deps.Signer.Address(), Confirmations: manager.Confirmations(), MaxGas: deps.MaxGas}
	k := &keeper.Keeper{Planner: planner, Strategies: cfg.strategies, Mode: cfg.mode, OperationTimeout: defaultOperationTimeout, Log: deps.Log.WithName(Name)}
	if cfg.mode == "send" {
		k.Sender = manager.Sender(Name)
	}
	return &Solver{keeper: k}, nil
}
