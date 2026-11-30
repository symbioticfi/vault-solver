package chain

import (
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/accounts"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/symbioticfi/merkle-executor/sdk/transaction"
)

func TestAccessListMustPreserveSuccessfulExecution(t *testing.T) {
	plain := simulationCall{Status: 1, GasUsed: 50_000, ReturnData: []byte{1}, Logs: []simulationLog{{Address: common.Address{1}, Data: []byte{2}}}}
	for _, tc := range []struct {
		name   string
		mutate func(*simulationCall)
		want   bool
	}{
		{"cheaper", func(c *simulationCall) { c.GasUsed-- }, true},
		{"same cost", func(*simulationCall) {}, false},
		{"revert", func(c *simulationCall) { c.GasUsed--; c.Status = 0 }, false},
		{"different output", func(c *simulationCall) { c.GasUsed--; c.ReturnData = []byte{2} }, false},
		{"different logs", func(c *simulationCall) { c.GasUsed--; c.Logs = nil }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listed := plain
			tc.mutate(&listed)
			if got := cheaperAccessList(plain, listed); got != tc.want {
				t.Fatalf("use access list=%t, want %t", got, tc.want)
			}
		})
	}
}

func TestBuilderRoutesReceiveIdenticalSignedBytes(t *testing.T) {
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_BUILDER_AUTH", hexutil.Encode(crypto.FromECDSA(key)))
	to := common.Address{2}
	chainID := big.NewInt(1)
	tx, err := types.SignNewTx(key, types.LatestSignerForChainID(chainID), &types.DynamicFeeTx{
		ChainID: chainID, To: &to, Gas: 21_000, GasFeeCap: big.NewInt(100),
	})
	if err != nil {
		t.Fatal(err)
	}
	target := transaction.BundleTarget{BlockNumber: 20, Latest: time.Unix(100, 0)}
	seen := make(chan string, 2)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var req struct {
			Method string         `json:"method"`
			Params [1]relayBundle `json:"params"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			t.Error(err)
			return
		}
		encoded, err := tx.MarshalBinary()
		if err != nil || req.Method != "eth_sendBundle" || req.Params[0].BlockNumber != "0x14" ||
			req.Params[0].MaxTimestamp != 100 || len(req.Params[0].Transactions) != 1 ||
			req.Params[0].Transactions[0] != hexutil.Encode(encoded) {
			t.Errorf("wrong target or transaction: %+v", req)
			return
		}
		address, value, _ := strings.Cut(r.Header.Get("X-Flashbots-Signature"), ":")
		sig, err := hexutil.Decode(value)
		if err != nil || len(sig) != 65 {
			t.Errorf("invalid header signature: %v", err)
			return
		}
		sig[64] -= 27
		pub, err := crypto.SigToPub(accounts.TextHash([]byte(crypto.Keccak256Hash(body).Hex())), sig)
		if err != nil || crypto.PubkeyToAddress(*pub).Hex() != address {
			t.Errorf("invalid header signer: %v", err)
			return
		}
		seen <- r.URL.Path
		ack := (common.Hash{12}).Hex()
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"bundleHash":"` + ack + `"}}`))
	})
	relay := httptest.NewServer(handler)
	defer relay.Close()
	send, err := NewBundleBroadcaster([]string{relay.URL + "/a", relay.URL + "/b"}, "TEST_BUILDER_AUTH")
	if err != nil {
		t.Fatal(err)
	}
	if err := send(t.Context(), tx, target); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case <-seen:
		case <-time.After(time.Second):
			t.Fatal("builder did not receive the bundle")
		}
	}
}
