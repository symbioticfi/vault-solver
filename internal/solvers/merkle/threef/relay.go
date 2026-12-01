package threef

import (
	"context"
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/symbioticfi/merkle-executor/sdk/protocolio"
	"github.com/symbioticfi/vault-solver/api/bindings/multicall3"

	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/txmanager"
)

// relayer delivers attested CCTP burns on their destination chain, where the manager receives the
// USDC. It is the only thing the solver sends outside Ethereum: receiveMessage accepts any caller
// when the burn set no destination caller, so the process signer sends it there and pays its gas,
// through that chain's own transaction manager (the signer's nonces there are its own).
//
// send blocks until the transaction confirms, so each batch runs in its own goroutine and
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

func relayRequest(transmitter common.Address, burns []*burn) txmanager.Request {
	request := txmanager.Request{Solver: Name, Label: "cctp_relay", To: transmitter, RevertDecoder: reverts}
	if len(burns) == 1 {
		request.Data = transmitterBinding.PackReceiveMessage(burns[0].message, burns[0].attestation)
		return request
	}
	// Required calls make gas estimation prove every delivery succeeds. An atomic failure
	// is split below so a bad or already consumed message cannot hold up the other burns.
	calls := make([]multicall3.Multicall3Call3, len(burns))
	for i, b := range burns {
		calls[i] = multicall3.Multicall3Call3{Target: transmitter, CallData: transmitterBinding.PackReceiveMessage(b.message, b.attestation)}
	}
	request.To = common.HexToAddress(protocolio.StandardMulticall3)
	request.Data = policyMulticall.PackAggregate3(calls)
	return request
}

// relay groups the ready burns that are not already being delivered.
func (r *relayer) relay(ctx context.Context, deliverable []*burn) {
	var batch []*burn
	r.mu.Lock()
	for _, b := range deliverable {
		if !r.inFlight[b.nonce] {
			r.inFlight[b.nonce] = true
			batch = append(batch, b)
		}
	}
	r.mu.Unlock()
	if len(batch) == 0 {
		return
	}
	r.running.Go(func() {
		defer func() {
			r.mu.Lock()
			for _, b := range batch {
				delete(r.inFlight, b.nonce)
			}
			r.mu.Unlock()
		}()
		r.deliver(ctx, batch)
	})
}

// wait returns once every started delivery has finished.
func (r *relayer) wait() { r.running.Wait() }

func (r *relayer) deliver(ctx context.Context, burns []*burn) {
	if ctx.Err() != nil {
		return
	}
	result := r.send(ctx, relayRequest(r.transmitter, burns))
	succeeded := result.Err == nil && result.Outcome.Included()
	rejected := result.Outcome == txmanager.OutcomeReverted ||
		(result.Outcome == txmanager.OutcomeSubmissionError && !result.NotAdmitted && result.Hash == (common.Hash{}) && len(result.Attempts) == 0)
	if len(burns) > 1 && rejected && ctx.Err() == nil {
		middle := len(burns) / 2
		r.deliver(ctx, burns[:middle])
		r.deliver(ctx, burns[middle:])
		return
	}
	for _, b := range burns {
		log := observability.Log(ctx).WithValues("burn", b.TxHash.Hex(), "nonce", b.nonce.Hex(), "amount", b.Amount.String())
		if succeeded {
			log.Info("3F bridge delivered", "tx", result.Hash.Hex())
			continue
		}
		// Another relayer can consume the message while our transaction is being prepared.
		if delivered, err := r.used(ctx, b.nonce); err == nil && delivered {
			log.V(1).Info("3F bridge was delivered by another relayer", "outcome", string(result.Outcome))
			continue
		}
		observability.ErrorUnlessCanceled(ctx, reverts.Explain(result.Err), "3F bridge delivery failed; the USDC stays in transit until it is delivered",
			"burn", b.TxHash.Hex(), "nonce", b.nonce.Hex(), "amount", b.Amount.String(), "outcome", string(result.Outcome), "tx", result.Hash.Hex())
	}
}
