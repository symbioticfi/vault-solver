package uniswapx

import (
	"context"
	"math/big"
	"slices"
	"time"

	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	liquidlanegas "github.com/symbioticfi/vault-solver/internal/liquidlane/gas"
	"github.com/symbioticfi/vault-solver/internal/observability"
)

type quoteState struct {
	epoch uint64
	// routes is this refresh's validated structural scope, independent of fillable capacity.
	routes         []liquidlane.Route
	inventory      []liquidlane.Inventory
	gasSnapshot    *liquidlanegas.Snapshot
	gasPrices      *liquidlanegas.PriceSnapshot
	maxFeePerGas   *big.Int
	chainTime      time.Time
	expiresAt      time.Time
	singleRouteFor map[common.Address]bool
}

func (s *Solver) refreshLoop(ctx context.Context, routes []liquidlane.Route) error {
	ticker := time.NewTicker(s.cfg.QuoteServer.RefreshInterval)
	defer ticker.Stop()
	var refreshes observability.Retries
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.refreshCh:
			if err := s.refreshQuoteState(ctx, routes); err != nil {
				refreshes.Fail(ctx, err, "requested quote state refresh failed")
			} else {
				refreshes.Ok(ctx)
			}
		case <-ticker.C:
			if err := s.refreshQuoteState(ctx, routes); err != nil {
				refreshes.Fail(ctx, err, "quote state refresh failed")
			} else {
				refreshes.Ok(ctx)
			}
		}
		// Only the already published, policy-filtered inventory can extend log metadata.
		if state := s.quoteState.Load(); state != nil {
			var tokens []common.Address
			for _, item := range state.inventory {
				if s.cfg.TokenPolicy.Allows(item.TokenIn) {
					tokens = append(tokens, item.TokenIn, item.TokenOut)
				}
			}
			s.tokenMetadata.WarmMetadataAsync(ctx, tokens, observability.Log(ctx).WithValues("chainId", s.chainID))
		}
	}
}

// refreshQuoteState roots one uniswapx.quote_refresh trace per refresh: it runs on the solver's own
// loop, not under any request.
func (s *Solver) refreshQuoteState(ctx context.Context, routes []liquidlane.Route) (err error) {
	ctx, end := tracer.Start(ctx, "uniswapx.quote_refresh")
	defer func() { end(err) }()

	timer := observability.StartOperation(s.operations.quoteRefresh)
	outcome := observability.ExternalOperationError
	defer func() { timer.Finish(ctx, outcome) }()

	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	epoch := s.quoteEpoch.Load()
	now, err := s.reader.latestBlockTime(ctx)
	if err != nil {
		return err
	}
	s.chainTime.Store(now.Unix())
	outcome, err = s.fillPath().refreshQuoteState(ctx, routes, epoch, now)
	return err
}

// refreshAdapterQuoteState publishes the adapter inventory read at chain time now.
func (s *Solver) refreshAdapterQuoteState(
	ctx context.Context, routes []liquidlane.Route, epoch uint64, now time.Time,
) (observability.ExternalOperationOutcome, error) {
	discountRoutes, discountErr := s.quoteRoutesWithDiscounts(ctx, routes, now)
	if discountErr != nil {
		s.discountRefreshes.Fail(ctx, discountErr, "refresh advertised discount routes")
	} else {
		s.discountRefreshes.Ok(ctx)
	}
	degraded := discountErr != nil || !discountRoutes.complete
	decisionRoutes := discountRoutes.routes
	listed := discountRoutes.listed
	current, err := s.reader.quoteSnapshot(ctx, decisionRoutes, s.cfg.Executor)
	if err != nil {
		return observability.ExternalOperationError, err
	}
	if s.cfg.usesDiscounts() {
		current.Direct = directInventoriesForAdapters(current.Direct, s.cfg.Adapters)
		if listed != nil {
			current.Direct = append(current.Direct, s.discountInventories(listed, current.Physical, now)...)
		}
	}
	maxFee := new(big.Int)
	if s.cfg.Gas != nil {
		maxFee, err = s.txm.MaxFeePerGas(ctx)
		if err != nil {
			return observability.ExternalOperationError, err
		}
	}
	serverNow := time.Now()
	if !s.publishQuoteState(epoch, &quoteState{
		routes:      slices.Clone(decisionRoutes),
		inventory:   current.Direct,
		gasSnapshot: current.GasSnapshot, gasPrices: current.GasPrices,
		maxFeePerGas: maxFee, chainTime: now, expiresAt: serverNow.Add(s.cfg.QuoteServer.QuoteTTL),
		singleRouteFor: s.cfg.TokenPolicy.SingleRouteTokens(),
	}) {
		observability.Log(ctx).V(1).Info("quote state refresh discarded: quote epoch moved during refresh",
			"epoch", epoch, "currentEpoch", s.quoteEpoch.Load())
		return observability.ExternalOperationSkipped, nil
	}
	if s.metrics != nil {
		s.metrics.quoteRefresh.Set(float64(time.Now().Unix()))
	}
	observability.Log(ctx).V(1).Info(
		"quote state refreshed",
		"epoch", epoch,
		"routes", len(decisionRoutes),
		"inventory", len(current.Direct),
		"physicalInventory", len(current.Physical),
		"gasAccounting", s.cfg.Gas != nil,
		"maxFeePerGas", maxFee.String(),
		"expiresAt", serverNow.Add(s.cfg.QuoteServer.QuoteTTL),
	)
	if degraded {
		return observability.ExternalOperationDegraded, nil
	}
	return observability.ExternalOperationSuccess, nil
}

func (s *Solver) publishQuoteState(epoch uint64, state *quoteState) bool {
	if s.quoteEpoch.Load() != epoch {
		return false
	}
	state.epoch = epoch
	s.quoteState.Store(state)
	if s.quoteEpoch.Load() != epoch {
		s.quoteState.CompareAndSwap(state, nil)
		return false
	}
	return true
}
