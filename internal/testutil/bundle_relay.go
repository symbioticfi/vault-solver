//go:build integration

package testutil

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
)

type Bundle struct {
	Block        hexutil.Uint64  `json:"blockNumber"`
	Transactions []hexutil.Bytes `json:"txs"`
}

// BundleRelay records accepted bundles and submits their bytes to local Anvil.
func BundleRelay(t *testing.T, client *ethclient.Client, accepted chan<- Bundle) string {
	t.Helper()
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Method string    `json:"method"`
			Params [1]Bundle `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if request.Method == "web3_clientVersion" {
			_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":"mock-builder"}`)
			return
		}
		bundle := request.Params[0]
		if request.Method != "eth_sendBundle" || len(bundle.Transactions) == 0 {
			http.Error(w, "invalid bundle", http.StatusBadRequest)
			return
		}
		for _, raw := range bundle.Transactions {
			var tx types.Transaction
			if err := tx.UnmarshalBinary(raw); err != nil || client.SendTransaction(r.Context(), &tx) != nil {
				http.Error(w, "Anvil rejected the transaction", http.StatusBadRequest)
				return
			}
		}
		if accepted != nil {
			select {
			case accepted <- bundle:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"bundleHash":"0x0100000000000000000000000000000000000000000000000000000000000000"}}`)
	}))
	t.Cleanup(relay.Close)
	return relay.URL
}
