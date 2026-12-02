package threef

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

// A real standard (finality 2000) CCTP v2 burn to Base: Ethereum transaction
// 0x925376504829ea004c4768f5c2277dae7b8bc647fe68147637c64143a0e14485, as Circle's API returned it.
const realMessage = "0x000000010000000000000006ba58f20892fd8562e7ebc48afa9607056d4c21a0a4733174c56c9ab25e7b4d4800000000000000000000000028b5a0e9c621a5badaa536219b3a228c8168cf5d00000000000000000000000028b5a0e9c621a5badaa536219b3a228c8168cf5d0000000000000000000000000000000000000000000000000000000000000000000007d0000007d000000001000000000000000000000000a0b86991c6218b36c1d19d4a2e9eb0ce3606eb480000000000000000000000002833b5aafc1cc8912c6ed6dbae149768ea4ab564000000000000000000000000000000000000000000000000000000002ca947b50000000000000000000000002833b5aafc1cc8912c6ed6dbae149768ea4ab564000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000"

var (
	realManager = common.HexToAddress("0x2833b5aafc1cc8912c6ed6dbae149768ea4ab564")
	realNonce   = common.HexToHash("0xba58f20892fd8562e7ebc48afa9607056d4c21a0a4733174c56c9ab25e7b4d48")
	realBurnTx  = common.HexToHash("0x925376504829ea004c4768f5c2277dae7b8bc647fe68147637c64143a0e14485")
)

func TestParseCCTPMessageMatchesMainnet(t *testing.T) {
	got, err := parseCCTPMessage(common.FromHex(realMessage))
	if err != nil {
		t.Fatal(err)
	}
	if got.DestinationDomain != 6 || got.Nonce != realNonce || got.MintRecipient != realManager || got.Amount.Int64() != 749291445 {
		t.Fatalf("message = %+v", got)
	}
	if _, err := parseCCTPMessage(common.FromHex(realMessage)[:300]); err == nil {
		t.Fatal("truncated message accepted")
	}
}

type fakeAttestations struct {
	messages map[common.Hash][]attestedMessage
	err      error
	calls    int
}

func (f *fakeAttestations) Messages(_ context.Context, _ uint32, tx common.Hash) ([]attestedMessage, error) {
	f.calls++
	return f.messages[tx], f.err
}

func TestTransitReconcile(t *testing.T) {
	complete := attestedMessage{Message: common.FromHex(realMessage), Attestation: []byte{1}, Complete: true}
	pending := attestedMessage{Message: nil, Attestation: nil, Complete: false}
	for _, tc := range []struct {
		name        string
		messages    []attestedMessage
		used        bool
		wantTransit int64
		wantRelay   int
		wantTracked int
	}{
		{"circle does not know the burn yet", nil, false, 749291445, 0, 1},
		{"circle has not attested yet", []attestedMessage{pending}, false, 749291445, 0, 1},
		{"attested and not delivered", []attestedMessage{complete}, false, 749291445, 1, 1},
		{"attested and delivered", []attestedMessage{complete}, true, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := newTransit(realManager, 0, 6)
			tr.add(burn{TxHash: realBurnTx, LogIndex: 7, Amount: big.NewInt(749291445)})
			api := &fakeAttestations{messages: map[common.Hash][]attestedMessage{realBurnTx: tc.messages}}
			used := func(_ context.Context, nonce common.Hash) (bool, error) {
				if nonce != realNonce {
					t.Fatalf("usedNonces asked for %s", nonce.Hex())
				}
				return tc.used, nil
			}
			inTransit, relay, err := tr.reconcile(t.Context(), api, used)
			if err != nil {
				t.Fatal(err)
			}
			if inTransit.Int64() != tc.wantTransit || len(relay) != tc.wantRelay || len(tr.burns) != tc.wantTracked {
				t.Fatalf("in transit %s, deliverable %d, tracked %d", inTransit, len(relay), len(tr.burns))
			}
		})
	}
}

func TestTransitFailsClosedAndAsksCircleOnce(t *testing.T) {
	tr := newTransit(realManager, 0, 6)
	tr.add(burn{TxHash: realBurnTx, Amount: big.NewInt(749291445)})
	down := &fakeAttestations{err: errors.New("circle unavailable")}
	unused := func(context.Context, common.Hash) (bool, error) { return false, nil }
	if _, _, err := tr.reconcile(t.Context(), down, unused); err == nil {
		t.Fatal("a Circle failure was read as in transit")
	}
	api := &fakeAttestations{messages: map[common.Hash][]attestedMessage{realBurnTx: {{Message: common.FromHex(realMessage), Attestation: []byte{1}, Complete: true}}}}
	for range 3 {
		if _, _, err := tr.reconcile(t.Context(), api, unused); err != nil {
			t.Fatal(err)
		}
	}
	if api.calls != 1 {
		t.Fatalf("Circle asked %d times for an attested burn", api.calls)
	}
	// Once attested, a Circle outage no longer blocks the ledger; a destination read failure does.
	if _, _, err := tr.reconcile(t.Context(), down, unused); err != nil {
		t.Fatalf("Circle outage blocked an attested burn: %v", err)
	}
	failing := func(context.Context, common.Hash) (bool, error) { return false, errors.New("rpc down") }
	if _, _, err := tr.reconcile(t.Context(), api, failing); err == nil {
		t.Fatal("a usedNonces failure was read as undelivered")
	}
}

func TestTransitIgnoresForeignMessagesAndKeepsResolvedBurns(t *testing.T) {
	tr := newTransit(common.HexToAddress("0x01"), 3, 6) // the real message is for another recipient
	tr.add(burn{TxHash: realBurnTx, Amount: big.NewInt(749291445)})
	api := &fakeAttestations{messages: map[common.Hash][]attestedMessage{realBurnTx: {{Message: common.FromHex(realMessage), Attestation: []byte{1}, Complete: true}}}}
	unused := func(context.Context, common.Hash) (bool, error) { return false, nil }
	if _, relay, err := tr.reconcile(t.Context(), api, unused); err != nil || len(relay) != 0 {
		t.Fatalf("foreign message adopted: relay %d err %v", len(relay), err)
	}
	// Two burns of the same amount in one transaction take one message each.
	two := newTransit(realManager, 0, 6)
	two.add(burn{TxHash: realBurnTx, LogIndex: 1, Amount: big.NewInt(749291445)})
	two.add(burn{TxHash: realBurnTx, LogIndex: 2, Amount: big.NewInt(749291445)})
	if _, relay, err := two.reconcile(t.Context(), api, unused); err != nil || len(relay) != 1 {
		t.Fatalf("one message served %d burns, err %v", len(relay), err)
	}
	// A rescan after the burn was resolved does not reset it.
	two.add(burn{TxHash: realBurnTx, LogIndex: 1, Amount: big.NewInt(749291445)})
	resolved := 0
	for _, b := range two.burns {
		if b.attested() {
			resolved++
		}
	}
	if resolved != 1 {
		t.Fatalf("rescan changed resolved burns: %d", resolved)
	}
}
