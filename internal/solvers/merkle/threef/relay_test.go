package threef

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/vault-solver/internal/txmanager"
)

func TestRelayDeliversEachBurnOnce(t *testing.T) {
	transmitter := common.HexToAddress("0x81d4")
	first := &burn{TxHash: common.HexToHash("0x01"), Amount: big.NewInt(5), message: common.FromHex(realMessage), attestation: []byte{1, 2, 3}, nonce: common.HexToHash("0xa1")}
	second := &burn{TxHash: common.HexToHash("0x02"), Amount: big.NewInt(7), message: []byte{9}, attestation: []byte{4}, nonce: common.HexToHash("0xa2")}

	var mu sync.Mutex
	var sent []txmanager.Request
	release := make(chan struct{})
	results := map[string]txmanager.Result{
		string(first.message):  {Outcome: txmanager.OutcomeConfirmed},
		string(second.message): {Outcome: txmanager.OutcomeSubmissionError, Err: errors.New("execution reverted: Nonce already used")},
	}
	usedReads := 0
	r := newRelayer(transmitter, func(_ context.Context, request txmanager.Request) txmanager.Result {
		mu.Lock()
		sent = append(sent, request)
		mu.Unlock()
		<-release
		for message, result := range results {
			if bytes.Contains(request.Data, []byte(message)) {
				return result
			}
		}
		return txmanager.Result{Err: errors.New("unexpected request")}
	}, func(_ context.Context, nonce common.Hash) (bool, error) {
		usedReads++
		return nonce == second.nonce, nil // someone else delivered the second
	})

	r.relay(t.Context(), []*burn{first, second})
	// A later pass still lists both: neither is sent again while its delivery is in flight.
	r.relay(t.Context(), []*burn{first, second})
	close(release)
	r.wait()

	if len(sent) != 2 {
		t.Fatalf("sent %d relays, want one per burn", len(sent))
	}
	for _, request := range sent {
		if request.To != transmitter || request.Solver != Name || request.Label != "cctp_relay" || request.GasLimit != 0 {
			t.Fatalf("request = %+v, want an estimated call to the transmitter", request)
		}
		if !bytes.Equal(request.Data[:4], transmitterBinding.PackReceiveMessage(nil, nil)[:4]) {
			t.Fatalf("request data %x is not receiveMessage", request.Data[:4])
		}
	}
	// Only the failed delivery asks whether the message was used after all.
	if usedReads != 1 {
		t.Fatalf("usedNonces read %d times, want once for the failed delivery", usedReads)
	}
	// Finished deliveries free their slot, so a burn still deliverable is tried again.
	r.relay(t.Context(), []*burn{first})
	r.wait()
	if len(sent) != 3 {
		t.Fatalf("sent %d relays, want the finished burn retried", len(sent))
	}
}
