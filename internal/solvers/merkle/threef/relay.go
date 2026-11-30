package threef

import (
	"context"
	"sync"

	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/txmanager"
)

// relayer delivers attested CCTP burns on their destination chain, where the manager receives the
// USDC. It is the only thing the solver sends outside Ethereum: receiveMessage accepts any caller
// when the burn set no destination caller, so the process signer sends it there and pays its gas,
// through that chain's own transaction manager (the signer's nonces there are its own).
//
// send blocks until the transaction confirms, so each delivery runs in its own goroutine and
// inFlight keeps a later pass from sending the same message again. inFlight is RAM only: after a
// restart a delivery still in the mempool may be sent a second time, and that one fails its gas
// estimate or reverts once the first lands.
type relayer struct {
	transmitter common.Address
	send        func(context.Context, txmanager.Request) txmanager.Result
	// used reads the destination's usedNonces at its latest block.
	used func(context.Context, common.Hash) (bool, error)

	mu       sync.Mutex
	inFlight map[common.Hash]bool // by CCTP nonce
	running  sync.WaitGroup
}

func newRelayer(transmitter common.Address, send func(context.Context, txmanager.Request) txmanager.Result, used func(context.Context, common.Hash) (bool, error)) *relayer {
	return &relayer{transmitter: transmitter, send: send, used: used, inFlight: make(map[common.Hash]bool)}
}

// relayRequest is the destination-chain transaction that delivers an attested burn.
func relayRequest(transmitter common.Address, b *burn) txmanager.Request {
	return txmanager.Request{Solver: Name, Label: "cctp_relay", To: transmitter, Data: transmitterBinding.PackReceiveMessage(b.message, b.attestation), RevertDecoder: reverts}
}

// relay starts a delivery for every deliverable burn that has none in flight and returns without
// waiting for them. A delivery that fails is retried by a later pass while the burn stays
// deliverable.
func (r *relayer) relay(ctx context.Context, deliverable []*burn) {
	for _, b := range deliverable {
		r.mu.Lock()
		busy := r.inFlight[b.nonce]
		r.inFlight[b.nonce] = true
		r.mu.Unlock()
		if busy {
			continue
		}
		r.running.Go(func() {
			defer func() {
				r.mu.Lock()
				delete(r.inFlight, b.nonce)
				r.mu.Unlock()
			}()
			r.deliver(ctx, b)
		})
	}
}

// wait returns once every started delivery has finished.
func (r *relayer) wait() { r.running.Wait() }

func (r *relayer) deliver(ctx context.Context, b *burn) {
	log := observability.Log(ctx).WithValues("burn", b.TxHash.Hex(), "nonce", b.nonce.Hex(), "amount", b.Amount.String())
	result := r.send(ctx, relayRequest(r.transmitter, b))
	if result.Err == nil && result.Outcome.Included() && result.Outcome != txmanager.OutcomeReverted {
		log.Info("3F bridge delivered", "tx", result.Hash.Hex())
		return
	}
	// Anyone may deliver a message: one that is used by now was delivered by someone else, which
	// is the outcome wanted.
	if delivered, err := r.used(ctx, b.nonce); err == nil && delivered {
		log.V(1).Info("3F bridge was delivered by another relayer", "outcome", string(result.Outcome))
		return
	}
	observability.ErrorUnlessCanceled(ctx, reverts.Explain(result.Err), "3F bridge delivery failed; the USDC stays in transit until it is delivered",
		"burn", b.TxHash.Hex(), "nonce", b.nonce.Hex(), "amount", b.Amount.String(), "outcome", string(result.Outcome), "tx", result.Hash.Hex())
}
