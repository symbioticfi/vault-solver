package threef

import (
	"context"
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/go-errors/errors"
	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/symbioticfi/merkle-executor/sdk/protocolio"
	"github.com/symbioticfi/merkle-executor/sdk/provider"

	vschain "github.com/symbioticfi/vault-solver/internal/chain"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/signer"
	"github.com/symbioticfi/vault-solver/internal/txmanager"
)

const (
	// ethereumBlockTime turns the burn scan window into a block count. Slots are never shorter,
	// so the count covers at least the window.
	ethereumBlockTime = 12 * time.Second
	// burnRescanDepth is how many recent Ethereum blocks every pass reads again, so a burn whose
	// block was reorganised out stops counting. Two epochs: older blocks are final.
	burnRescanDepth = 64
)

// ethereumChain is what a remote chain's runtime reads on Ethereum.
type ethereumChain interface {
	provider.Reader
	logReader
	HeaderByNumber(ctx context.Context, number *big.Int) (*types.Header, error)
}

// remoteChain is one configured chain at run time: the manager's funding token there, the burns
// on their way to it, and their delivery. It is used from the solver's Run goroutine only; the
// relayer's deliveries run on their own.
type remoteChain struct {
	id               uint64
	account, manager common.Address
	token            common.Address // the funding token on Ethereum
	asset            common.Address // the funding token on that chain
	tokenMessenger   common.Address // on Ethereum
	transmitter      common.Address // on that chain

	ethereum     ethereumChain
	client       chainReads
	attestations attestations
	transit      *transit
	relayer      *relayer

	scanWindow time.Duration
	scanned    uint64 // last Ethereum block scanned for burns; 0 before the first pass

	bridgeBook    *bridgeBook
	confirmations uint64
	sourceNonce   func(context.Context, common.Address, *big.Int) (uint64, error)
}

// newRemoteChain checks the chain is the one the recipes describe and that the account controls
// its manager there, and finds the CCTP contracts on both sides from the fund recipe's burn: the
// destination's TokenMessenger is the one Ethereum's registers for the burn's domain.
func newRemoteChain(ctx context.Context, cfg chainConfig, account common.Address, fund fundRecipe, mint mintRecipe, ethereumReads ethereumChain, client chainReads, api attestations, send func(context.Context, txmanager.Request) txmanager.Result) (*remoteChain, error) {
	manager := common.HexToAddress(cfg.Manager)
	if err := verifyManagerControl(ctx, client, nil, manager, account); err != nil {
		return nil, err
	}
	_, sourceDomain, err := transmitterDomain(ctx, ethereumReads, nil, fund.TokenMessenger)
	if err != nil {
		return nil, err
	}
	raw, err := ethereumReads.CallContract(ctx, ethereum.CallMsg{To: &fund.TokenMessenger, Data: tokenMessengerBinding.PackRemoteTokenMessengers(fund.Domain)}, nil)
	if err != nil {
		return nil, errors.Errorf("TokenMessenger %s remote messenger of domain %d read: %w", fund.TokenMessenger.Hex(), fund.Domain, err)
	}
	registered, err := tokenMessengerBinding.UnpackRemoteTokenMessengers(raw)
	remote := common.BytesToAddress(registered[:])
	if err != nil || remote == (common.Address{}) || addressTopic(remote) != registered {
		return nil, errors.Errorf("TokenMessenger %s registers %s for domain %d, not a contract address: %v", fund.TokenMessenger.Hex(), common.Hash(registered).Hex(), fund.Domain, err)
	}
	transmitter, domain, err := transmitterDomain(ctx, client, nil, remote)
	if err != nil {
		return nil, err
	}
	if domain != fund.Domain {
		return nil, errors.Errorf("chain %d is CCTP domain %d, but the fund recipe burns towards domain %d", cfg.ChainID, domain, fund.Domain)
	}
	var relay *relayer
	if send != nil {
		relay = newRelayer(transmitter, send, func(ctx context.Context, nonce common.Hash) (bool, error) {
			return usedNonce(ctx, client, nil, transmitter, nonce)
		})
	}
	return &remoteChain{
		id: cfg.ChainID, account: account, manager: manager, token: fund.Token, asset: mint.FundingAsset, tokenMessenger: fund.TokenMessenger, transmitter: transmitter,
		ethereum: ethereumReads, client: client, attestations: api,
		transit: newTransit(manager, sourceDomain, fund.Domain), relayer: relay, scanWindow: cfg.burnScanWindow, confirmations: cfg.Confirmations,
	}, nil
}

// openRemoteChain dials the chain and builds the transaction manager its relays go through: the
// process signer sends there under its own nonce sequence. The caller starts the manager.
func openRemoteChain(ctx context.Context, cfg chainConfig, account common.Address, fund fundRecipe, mint mintRecipe, ethereumReads ethereumChain, key signer.Signer, api attestations, send bool, reg prometheus.Registerer, log logr.Logger) (*remoteChain, *txmanager.Manager, error) {
	client, err := vschain.Dial(ctx, []string{cfg.RPCURL}, "", protocolio.StandardMulticall3, 0)
	if err != nil {
		// The URL may carry a provider key, so the dial error is not wrapped.
		return nil, nil, errors.Errorf("chain %d: cannot reach its RPC", cfg.ChainID)
	}
	if id := client.ChainID(); !id.IsUint64() || id.Uint64() != cfg.ChainID {
		return nil, nil, errors.Errorf("chains[%d].rpcUrl serves chain %s", cfg.ChainID, id)
	}
	var sender *txmanager.Manager
	var submit func(context.Context, txmanager.Request) txmanager.Result
	if send {
		log = log.WithValues("chainId", cfg.ChainID)
		var metrics *txmanager.Metrics
		if reg != nil {
			// The same series as the Ethereum sender's, told apart by chain_id; they include the
			// signer's balance on that chain.
			if metrics, err = txmanager.NewMetrics(prometheus.WrapRegistererWith(prometheus.Labels{"chain_id": client.ChainID().String()}, reg)); err != nil {
				return nil, nil, errors.Errorf("chain %d transaction metrics: %w", cfg.ChainID, err)
			}
		}
		sender = txmanager.NewWithMetrics(client, key, client.ChainID(), txmanager.Config{Confirmations: cfg.Confirmations, MaxFeeGwei: cfg.MaxFeeGwei}, metrics, log)
		if err := sender.Initialize(ctx); err != nil {
			return nil, nil, errors.Errorf("chain %d transaction manager: %w", cfg.ChainID, err)
		}
		balance, err := client.BalanceAt(ctx, key.Address(), nil)
		if err != nil {
			return nil, nil, errors.Errorf("chain %d signer balance read: %w", cfg.ChainID, err)
		}
		if balance.Sign() == 0 {
			log.Error(errors.Errorf("signer %s holds no native token on chain %d", key.Address().Hex(), cfg.ChainID), "3F relays cannot be paid for; bridged funds will not be delivered until the signer is funded")
		}
		submit = sender.Send
	}
	remote, err := newRemoteChain(ctx, cfg, account, fund, mint, ethereumReads, client, api, submit)
	if err != nil {
		return nil, nil, errors.Errorf("chain %d: %w", cfg.ChainID, err)
	}
	return remote, sender, nil
}

// observe brings the chain's picture up to date: the burns in new Ethereum blocks, then the
// manager's balance and every burn's delivery state at one block of the chain, so an amount is in
// exactly one of the two. It starts deliveries for the attested burns and returns the block read.
// Any failure leaves the amounts unknown for this pass. The cash carries no commitments yet.
func (c *remoteChain) observe(ctx context.Context) (remoteCash, *big.Int, error) {
	head, err := c.ethereum.HeaderByNumber(ctx, nil)
	if err != nil {
		return remoteCash{}, nil, errors.Errorf("ethereum head: %w", err)
	}
	latest := head.Number.Uint64()
	from := uint64(0)
	if c.scanned == 0 {
		if window := uint64(c.scanWindow / ethereumBlockTime); latest > window {
			from = latest - window
		}
	} else if c.scanned > burnRescanDepth {
		from = c.scanned - burnRescanDepth
	}
	attempts := c.reservationAttempts()
	from = c.trackReservedBurns(attempts, from)
	if err := scanBurns(ctx, c.ethereum, c.tokenMessenger, c.account, c.token, from, latest, c.transit); err != nil {
		return remoteCash{}, nil, err
	}
	c.scanned = latest

	pinned, err := c.client.HeaderByNumber(ctx, nil)
	if err != nil {
		return remoteCash{}, nil, errors.Errorf("chain %d head: %w", c.id, err)
	}
	block := pinned.Number
	raw, err := c.client.CallContract(ctx, ethereum.CallMsg{To: &c.asset, Data: tokenABI.PackBalanceOf(c.manager)}, block)
	if err != nil {
		return remoteCash{}, nil, errors.Errorf("chain %d manager balance read: %w", c.id, err)
	}
	balance, err := tokenABI.UnpackBalanceOf(raw)
	if err != nil {
		return remoteCash{}, nil, errors.Errorf("chain %d manager balance: %w", c.id, err)
	}
	inTransit, deliverable, err := c.transit.reconcile(ctx, c.attestations, func(ctx context.Context, nonce common.Hash) (bool, error) {
		return usedNonce(ctx, c.client, block, c.transmitter, nonce)
	})
	if err != nil {
		return remoteCash{}, nil, err
	}
	if c.relayer != nil {
		c.relayer.relay(ctx, deliverable)
	} else if len(deliverable) > 0 {
		observability.Log(ctx).V(1).Info("3F relays ready in simulate mode", "chainId", c.id, "count", len(deliverable))
	}
	bridges, err := c.observeReservations(ctx, pinned, attempts)
	if err != nil {
		return remoteCash{}, nil, err
	}
	return remoteCash{Manager: balance, Transit: inTransit, Committed: new(big.Int), bridges: bridges}, block, nil
}
