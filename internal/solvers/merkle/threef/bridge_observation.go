package threef

import (
	"context"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/go-errors/errors"
)

func (c *remoteChain) bridgeRoute() bridgeRoute {
	return bridgeRoute{Chain: c.id, Manager: c.manager, Asset: c.asset, SourceToken: c.token, TokenMessenger: c.tokenMessenger}
}

type routeAttempt struct {
	bridgeAttemptID

	hashes []common.Hash
	batch  bridgeBatch
}

func (c *remoteChain) reservationAttempts() []routeAttempt {
	if c.bridgeBook == nil {
		return nil
	}
	var out []routeAttempt
	route := c.bridgeRoute()
	for _, attempt := range c.bridgeBook.snapshot() {
		for _, batch := range attempt.Batches {
			if batch.Route == route {
				out = append(out, routeAttempt{bridgeAttemptID: attempt.bridgeAttemptID, hashes: attempt.Hashes, batch: batch})
			}
		}
	}
	return out
}

// Keep tracked deliveries visible so they can be rechecked at the same Base
// block as the balance. On startup, include old journaled burns in the scan.
func (c *remoteChain) trackReservedBurns(attempts []routeAttempt, from uint64) uint64 {
	c.transit.reserved = make(map[common.Hash]bool)
	for _, attempt := range attempts {
		for _, hash := range attempt.hashes {
			c.transit.reserved[hash] = true
		}
		if c.scanned == 0 {
			from = min(from, attempt.batch.SourceBlock)
		}
	}
	return from
}

func (c *remoteChain) observeReservations(ctx context.Context, pinned *types.Header, attempts []routeAttempt) (bridgeBalances, error) {
	var cash bridgeBalances
	if len(attempts) == 0 {
		return cash, nil
	}
	confirmed, err := c.confirmedReservationBlock(ctx, pinned)
	if err != nil {
		return cash, err
	}
	released := make(map[bridgeAllocationID]bool)
	failed := make(map[bridgeAttemptID]bool)
	authorizations := make(map[common.Address]bool)
	var finalizedNonce *uint64
	for _, attempt := range attempts {
		var live []bridgeAllocation
		for _, allocation := range attempt.batch.Allocations {
			release, err := c.reservationReleased(ctx, confirmed, allocation, authorizations)
			if err != nil {
				return cash, err
			}
			if release {
				released[allocation.id()] = true
			} else {
				live = append(live, allocation)
			}
		}
		if len(live) == 0 {
			continue
		}
		burn, err := c.reservationBurn(attempt)
		if err != nil {
			return cash, err
		}
		if burn != nil {
			if err := cash.applyBurn(burn, live); err != nil {
				return cash, err
			}
			continue
		}
		if finalizedNonce == nil {
			nonce, err := c.finalizedSourceNonce(ctx)
			if err != nil {
				return cash, err
			}
			finalizedNonce = &nonce
		}
		if attempt.Nonce < *finalizedNonce {
			// A finalized source nonce with no matching burn proves this
			// attempt never funded anything. Future funding may retry.
			failed[attempt.bridgeAttemptID] = true
		} else {
			if cash.pending == nil {
				cash.pending = make(map[common.Address]*big.Int)
			}
			for _, a := range live {
				addBridgeAmount(cash.pending, a.Request, a.Amount)
			}
		}
	}
	return cash, c.bridgeBook.prune(c.bridgeRoute(), released, failed)
}

func (c *remoteChain) finalizedSourceNonce(ctx context.Context) (uint64, error) {
	head, err := c.ethereum.HeaderByNumber(ctx, big.NewInt(int64(rpc.FinalizedBlockNumber)))
	if err != nil {
		return 0, errors.Errorf("finalized source block for pending bridge: %w", err)
	}
	if head == nil || head.Number == nil {
		return 0, errors.New("finalized source block for pending bridge was missing")
	}
	if head.Number.Uint64() > c.scanned {
		// The burn scan must cover the same block before inferring absence.
		return 0, nil
	}
	nonce, err := c.sourceNonce(ctx, c.bridgeBook.owner.Signer, head.Number)
	if err != nil {
		return 0, errors.Errorf("finalized nonce for pending bridge: %w", err)
	}
	return nonce, nil
}

func (c *remoteChain) confirmedReservationBlock(ctx context.Context, pinned *types.Header) (*types.Header, error) {
	if c.confirmations == 0 {
		return pinned, nil
	}
	if pinned.Number.Uint64() < c.confirmations {
		return nil, nil
	}
	height := new(big.Int).SetUint64(pinned.Number.Uint64() - c.confirmations)
	header, err := c.client.HeaderByNumber(ctx, height)
	if err != nil {
		return nil, errors.Errorf("confirmed Base reservation block: %w", err)
	}
	if header == nil || header.Number == nil || header.Number.Cmp(height) != 0 {
		return nil, errors.New("confirmed reservation block did not match the requested height")
	}
	return header, nil
}

func (c *remoteChain) reservationReleased(ctx context.Context, confirmed *types.Header, a bridgeAllocation, authorizations map[common.Address]bool) (bool, error) {
	if confirmed == nil || confirmed.Number.Uint64() < a.AuthBlock {
		return false, nil
	}
	if !time.Unix(int64(confirmed.Time), 0).Before(a.Deadline) {
		return true, nil
	}
	if revoked, ok := authorizations[a.Request]; ok {
		return revoked, nil
	}
	// A confirmed zero authorization is the on-chain result of a completed
	// mint or revocation. A missing API offer or failed RPC cannot release it.
	pt, _, err := c.authorizedMint(ctx, a.Request, confirmed.Number)
	if err != nil {
		return false, err
	}
	authorizations[a.Request] = pt.Sign() == 0
	return authorizations[a.Request], nil
}

func (c *remoteChain) authorizedMint(ctx context.Context, request common.Address, block *big.Int) (principal, yield *big.Int, err error) {
	raw, err := c.client.CallContract(ctx, ethereum.CallMsg{To: &request, Data: requestABI.PackMintAuthorization(c.manager)}, block)
	if err != nil {
		return nil, nil, readFailure("mintAuthorization read on request "+request.Hex(), err)
	}
	authorized, err := requestABI.UnpackMintAuthorization(raw)
	if err != nil {
		return nil, nil, errors.Errorf("3f invalid mintAuthorization on request %s: %w", request.Hex(), err)
	}
	return authorized.PtAmount, authorized.YtAmount, nil
}

func (c *remoteChain) reservationBurn(attempt routeAttempt) (*burn, error) {
	var found *burn
	for _, hash := range attempt.hashes {
		for key, candidate := range c.transit.burns {
			if key.tx != hash {
				continue
			}
			if found != nil {
				return nil, errors.Errorf("multiple CCTP burns match reservation at source nonce %d", attempt.Nonce)
			}
			found = candidate
		}
	}
	return found, nil
}

func (b *bridgeBalances) applyBurn(burn *burn, live []bridgeAllocation) error {
	total := new(big.Int)
	for _, a := range live {
		total.Add(total, a.Amount)
		b.add(a.Request, a.Amount, burn.delivered)
	}
	if total.Cmp(burn.Amount) > 0 {
		return errors.Errorf("CCTP burn %s of %s is smaller than its reserved USDC %s", burn.TxHash, burn.Amount, total)
	}
	return nil
}
