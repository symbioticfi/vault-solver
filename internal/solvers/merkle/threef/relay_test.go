package threef

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"sync"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/merkle-executor/sdk/protocolio"
	"github.com/symbioticfi/vault-solver/api/bindings/multicall3"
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
		if request.To == common.HexToAddress(protocolio.StandardMulticall3) {
			return txmanager.Result{Outcome: txmanager.OutcomeReverted}
		}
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

	if len(sent) != 3 || sent[0].To != common.HexToAddress(protocolio.StandardMulticall3) {
		t.Fatalf("sent %d relays, want a failed batch then one per burn", len(sent))
	}
	for _, request := range sent[1:] {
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
	if len(sent) != 4 {
		t.Fatalf("sent %d relays, want the finished burn retried", len(sent))
	}
}

func TestRelayBatchesReadyBurns(t *testing.T) {
	transmitter := common.HexToAddress("0x81d4")
	first := &burn{Amount: big.NewInt(5), message: []byte{1}, attestation: []byte{3}, nonce: common.HexToHash("0xa1")}
	second := &burn{Amount: big.NewInt(7), message: []byte{2}, attestation: []byte{4}, nonce: common.HexToHash("0xa2")}
	release := make(chan struct{})
	var sent []txmanager.Request
	r := newRelayer(transmitter, func(_ context.Context, request txmanager.Request) txmanager.Result {
		<-release
		sent = append(sent, request)
		return txmanager.Result{Outcome: txmanager.OutcomeConfirmed}
	}, nil)
	r.relay(t.Context(), []*burn{first, second})
	r.relay(t.Context(), []*burn{second})
	close(release)
	r.wait()
	if len(sent) != 1 || sent[0].To != common.HexToAddress(protocolio.StandardMulticall3) {
		t.Fatalf("relays = %+v, want one batch to Multicall3", sent)
	}
	want := policyMulticall.PackAggregate3([]multicall3.Multicall3Call3{
		{Target: transmitter, CallData: transmitterBinding.PackReceiveMessage(first.message, first.attestation)},
		{Target: transmitter, CallData: transmitterBinding.PackReceiveMessage(second.message, second.attestation)},
	})
	if !bytes.Equal(sent[0].Data, want) {
		t.Fatalf("incorrect relay batch calldata %x", sent[0].Data)
	}
}
