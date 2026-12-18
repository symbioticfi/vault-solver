package rfq

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/permit/permittest"
)

func TestPermitReactorPinAndQuoteShape(t *testing.T) {
	for _, bad := range []string{"0x0000000000000000000000000000000000000010", "0x0000000000000000000000000000000000000000", "invalid"} {
		if _, err := parseCfg(t, minimalConfig+oneAdapter+"reactor: '"+bad+"'\n"); err == nil {
			t.Fatal("invalid reactor pin accepted")
		}
	}
	for _, settings := range []string{"", "quoteOnly: true\n"} {
		cfg, err := parseCfg(t, minimalConfig+oneAdapter+settings)
		if err != nil {
			t.Fatal(err)
		}
		srv := testServer()
		srv.quotes, _ = buildServices(cfg, 1, newStore(srv.quotes.now), nil, nil, srv.quotes.laneAvailable, srv.quotes.strategy, srv.quotes.log)
		srv.quotes.resolveRoute = testNativeQuoteRoute
		body := validQuoteBody()
		body.Adapters[0].Adapter = cfg.Adapters[0].Adapter.Hex()
		rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, body)
		var response map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		for key := range response {
			if strings.Contains(strings.ToLower(key), "permit") {
				t.Fatalf("unexpected permit field on solver quote: %s", key)
			}
		}
		if rr.Code != http.StatusOK || response["filler"] != lowerAddr(cfg.Executor) || response["quoteId"] != body.QuoteID {
			t.Fatalf("unexpected response %s", rr.Body.String())
		}
	}
}

func TestNativePermitFill(t *testing.T) {
	reactor := common.HexToAddress("0x852")
	signed := `{"permitSignature":"0x` + strings.Repeat("11", 32) + strings.Repeat("22", 32) + `1c","permitAmount":`
	for _, tc := range []struct {
		name           string
		status         int
		body           string
		method         string
		lookups, sends int
	}{
		{"ordinary", 200, `{"permitSignature":null,"permitAmount":null}`, "fill", 1, 1},
		{"mismatched ID", 200, signed + `"EXACT"}`, "", 0, 0},
		{"missing field", 200, `{}`, "", 1, 0},
		{"missing mode", 200, `{"permitSignature":null}`, "", 1, 0},
		{"unpaired mode", 200, `{"permitSignature":null,"permitAmount":"FULL"}`, "", 1, 0},
		{"unpaired signature", 200, signed + `null}`, "", 1, 0},
		{"unsupported mode", 200, signed + `"OTHER"}`, "", 1, 0},
		{"unavailable", 404, `{}`, "", 1, 0},
		{"exact", 200, signed + `"EXACT"}`, "fillWithPermit", 1, 1},
		{"full", 200, signed + `"FULL"}`, "fillWithFullPermit", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, be := fillFixtures(t)
			if tc.name == "mismatched ID" {
				be.executable.OrderID = "o2"
			}
			txm := &fakeTxm{result: confirmedTxResult()}
			e := newExec(t, st, be, txm)
			var lookups atomic.Int32
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lookups.Add(1)
				if r.URL.Path != "/api-internal/v1/orders/o1/permit" || r.URL.Query().Get("filler") != lowerAddr(e.executor) {
					t.Error("wrong private lookup")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer endpoint.Close()
			e.permits = permittest.New(t, endpoint.URL, e.executor, reactor)
			syncCycle(t.Context(), e)
			if int(lookups.Load()) != tc.lookups || txm.calls != tc.sends {
				t.Fatalf("permit lookups %d, sends %d", lookups.Load(), txm.calls)
			}
			if txm.calls == 0 {
				return
			}
			req := txm.lastReq
			order := sampleOrder()
			ordinary, err := encodeFill(order, []byte{0xab, 0xcd}, directSwaps(baseFillPlan(), tIn, e.executor), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if req.To != e.executor {
				t.Fatal("wrong outer target")
			}
			if tc.method == "fill" {
				if !bytes.Equal(req.Data, ordinary) {
					t.Fatal("ordinary upgraded fill changed")
				}
				return
			}
			selector := crypto.Keccak256([]byte(tc.method + strings.TrimSuffix(strings.TrimPrefix(fillSignature, "fill"), ")") + ",uint8,bytes32,bytes32)"))[:4]
			if len(req.Data) < 4 || !bytes.Equal(req.Data[:4], selector) {
				t.Fatal("did not submit a typed permit fill")
			}
			args, err := executorABI.Methods[tc.method].Inputs.Unpack(req.Data[4:])
			if err != nil {
				t.Fatal(err)
			}
			if len(args) != 8 || args[5] != uint8(28) || args[6] != [32]byte(bytes.Repeat([]byte{0x11}, 32)) || args[7] != [32]byte(bytes.Repeat([]byte{0x22}, 32)) {
				t.Fatal("permit signature mismatch")
			}
			got, err := executorABI.Methods["fill"].Inputs.Pack(args[:5]...)
			if err != nil || !bytes.Equal(ordinary[4:], got) {
				t.Fatalf("signed order or native calls changed: %v", err)
			}
		})
	}
}
