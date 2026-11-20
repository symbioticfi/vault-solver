// Package redstoneoev implements the RedStone Atom OEV solver: it subscribes to OEV auctions over
// WebSocket, delegates bid/skip decisions to a configured strategy, signs EXECUTOR_V6 bids, and replies
// with solve payloads that settle through strategy-selected callback operationData. The built-in default
// strategy is the Morpho/LiquidLane liquidation path. The solver registers itself via init(). See
// docs/OEV-PLAN.md.
package redstoneoev

import (
	"math/big"
	"sync"
	"sync/atomic"

	"github.com/go-logr/logr"

	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solver"
	"github.com/symbioticfi/vault-solver/internal/solvers/redstoneoev/strategies/types"
)

// Name is the registry key that selects this solver from config.
const Name = "redstone-oev"

const stateRefreshOperation = "state_refresh"

//nolint:gochecknoinits // self-registration with the solver framework is the intended plugin pattern.
func init() {
	solver.Register(Name, factory)
}

// Solver is the RedStone OEV solver runtime.
type Solver struct {
	cfg                  *Config
	deps                 solver.Deps
	chainID              *big.Int
	dryRun               bool // OEV_DRY_RUN: observe mode: sign + log would-bids, never send (env knob, not config)
	strategyName         string
	stateSource          stateSnapshotSource
	strategy             types.Strategy
	nonces               *nonceStore
	breaker              *breaker
	metrics              *metrics
	stateRefreshObserver *observability.OperationObserver
	ws                   *wsClient
	seen                 *seenAuctions // de-dup of already-processed auction ids, touched before bid dispatch
	log                  logr.Logger

	// links remembers each sent bid's auction span so the result frames that arrive later — in their
	// own trace — can link back to it (spec §12). Best effort: a miss changes nothing.
	links *observability.SpanLinks

	state stateCache // cached executor accounting, refreshed by the ops loop
	// stateRefreshCh coalesces event-driven refresh requests without blocking the WS read loop on RPC.
	stateRefreshCh chan struct{}

	// resMu guards enqueued-but-unresolved bids. pruneReservations frees a bid once it RESOLVES: its nonce fell
	// below the on-chain nonce (enqueued -> settled or reverted; the fresh read reflects it) or it aged past
	// reservationTTL as a last-resort cleanup for missed result frames.
	resMu             sync.Mutex
	res               []reservedBid
	bidLifecycle      map[string]*bidLifecycleRecord
	bidLifecycleOrder []string

	// bidMu keeps bid decisions ordered while auction frames are dispatched off the WS read loop. This
	// preserves the pending-auction snapshot semantics strategies use to avoid overlapping bids.
	bidMu sync.Mutex
	// Admission happens on the WS reader before spawning; at most one decision runs.
	auctionBusy    atomic.Bool
	auctionWorkers sync.WaitGroup
	stateRefreshes observability.Retries // the ops loop's refresh; startup failures stay Error

	// replayer re-runs our failed settlements to name the revert; nil disables it. replayBusy admits one
	// replay at a time and replays joins them on shutdown.
	replayer   settlementReplayer
	replayBusy atomic.Bool
	replays    sync.WaitGroup
}

// Name identifies the solver.
func (s *Solver) Name() string { return Name }

// RequiresTxManager is false because RedStone's auctioneer submits settlement transactions.
func (*Solver) RequiresTxManager() bool { return false }
