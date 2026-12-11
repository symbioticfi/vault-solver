package bridgefacilitator

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/go-logr/logr"
)

// fakeSigner is a minimal signer.Signer test double that signs nothing meaningful (65 zero bytes).
type fakeSigner struct{ addr common.Address }

func (s fakeSigner) Address() common.Address { return s.addr }
func (fakeSigner) SignHash(_ common.Hash) ([]byte, error) {
	return make([]byte, 65), nil
}
func (fakeSigner) SignTx(
	_ context.Context,
	tx *types.Transaction,
	_ *big.Int,
) (*types.Transaction, error) {
	return tx, nil
}

func TestAPIClient_ListOffers_SignedPerAdapter(t *testing.T) {
	var gotMaker, gotAuth, gotKey, gotDeadline, gotChainID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/offer" {
			t.Errorf("offer path = %q, want /v1/offer", r.URL.Path)
		}
		gotMaker = r.URL.Query().Get("maker")
		gotDeadline = r.URL.Query().Get("deadline")
		gotChainID = r.URL.Query().Get("chainId")
		gotAuth = r.Header.Get("Authorization")
		gotKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	adapter := common.HexToAddress("0x0000000000000000000000000000000000000042")
	ac := newAPIClient(srv.URL, fakeSigner{}, big.NewInt(11155111), 5*time.Second, logr.Discard())
	if _, err := ac.listOffers(context.Background(), adapter); err != nil {
		t.Fatalf("listOffers: %v", err)
	}
	chainID, _ := strconv.ParseFloat(gotChainID, 64) // generated client serializes chainId as a float
	if gotMaker != lowerAddr(adapter) || gotDeadline == "" || chainID != 11155111 ||
		!strings.HasPrefix(gotAuth, "Bearer 0x") || gotKey != "" {
		t.Fatalf("maker=%q chainId=%q deadline=%q auth=%q key=%q", gotMaker, gotChainID, gotDeadline, gotAuth, gotKey)
	}
}

func TestAPIClient_CancelOffer_SignedPerAdapter(t *testing.T) {
	var body map[string]any
	status := "CANCELLED"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/offer/cancel" || r.Header.Get("x-api-key") != "" {
			t.Errorf("path = %q key = %q, want a keyless /v1/offer/cancel", r.URL.Path, r.Header.Get("x-api-key"))
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":7,"status":"` + status + `"}`))
	}))
	defer srv.Close()

	adapter := common.HexToAddress("0x00000000000000000000000000000000000000Aa")
	ac := newAPIClient(srv.URL, fakeSigner{}, big.NewInt(11155111), 5*time.Second, logr.Discard())
	if err := ac.cancelOffer(context.Background(), adapter, 7); err != nil {
		t.Fatalf("cancelOffer: %v", err)
	}
	signature, _ := body["signature"].(string)
	if body["offerId"] != float64(7) || body["maker"] != lowerAddr(adapter) || body["chainId"] != float64(11155111) ||
		body["deadline"] == nil || len(signature) != 132 {
		t.Fatalf("cancel body = %#v", body)
	}
	// Only a confirmed cancellation frees the offer's liquidity.
	status = "ACCEPTED"
	if err := ac.cancelOffer(context.Background(), adapter, 7); err == nil || !strings.Contains(err.Error(), "did not confirm cancellation") {
		t.Fatalf("an offer left ACCEPTED must be an error, got %v", err)
	}
	status = "CANCELLED"
	if err := ac.cancelOffer(context.Background(), adapter, 8); err == nil || !strings.Contains(err.Error(), "returned offer 7") {
		t.Fatalf("a response naming another offer must be an error, got %v", err)
	}
	// An ID float32 cannot hold exactly is never signed or sent.
	body = nil
	for _, id := range []int64{0, 1 << 24} {
		if err := ac.cancelOffer(context.Background(), adapter, id); err == nil || body != nil {
			t.Fatalf("offer ID %d: err %v, sent %v", id, err, body)
		}
	}
}
