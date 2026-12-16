package rfq

import (
	"bytes"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/symbioticfi/vault-solver/api/bindings/erc20"
	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/api/rfqbackend"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/permit/permittest"
)

func TestPermitQuoteRequiresOptIn(t *testing.T) {
	const enable = "supportsPermit: true\n"
	for _, bad := range []string{enable + "quoteOnly: true\n", enable + "reactor: \"0x0000000000000000000000000000000000000010\"\n", enable + "reactor: \"0x0000000000000000000000000000000000000000\"\n"} {
		if _, err := parseCfg(t, minimalConfig+oneAdapter+bad); err == nil {
			t.Fatal("invalid permit settings accepted")
		}
	}
	for _, settings := range []string{"", enable} {
		cfg, err := parseCfg(t, minimalConfig+oneAdapter+settings)
		if err != nil {
			t.Fatal(err)
		}
		srv := testServer()
		q, _ := buildServices(cfg, 1, newStore(srv.quotes.now), nil, nil, srv.quotes.laneAvailable, srv.quotes.strategy, srv.quotes.log)
		srv.quotes.supportsPermit = q.supportsPermit
		rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, validQuoteBody())
		var response map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		got, ok := response["supportsPermit"].(bool)
		if rr.Code != http.StatusOK || ok != (settings != "") || ok && !got || response["filler"] != lowerAddr(cfg.Executor) {
			t.Fatalf("unexpected response %s", rr.Body.String())
		}
	}
}

func TestNativePermitFill(t *testing.T) {
	reactor := common.HexToAddress("0x852")
	for _, tc := range []struct {
		name                        string
		enabled, flagged, available bool
		lookups, sends              int
	}{
		{"normal", true, false, false, 0, 1},
		{"opt out", false, false, false, 0, 1},
		{"disabled", false, true, true, 0, 0},
		{"unavailable", true, true, false, 1, 0},
		{"permit", true, true, true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, be := fillFixtures(t)
			be.executable.HasPermit = orderFromModel(&rfqbackend.OrdersResponseOrdersInner{HasPermit: &tc.flagged}).HasPermit
			txm := &fakeTxm{result: confirmedTxResult()}
			e := newExec(t, st, be, txm)
			var lookups atomic.Int32
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lookups.Add(1)
				if r.URL.Path != "/api-internal/v1/orders/o1/permit" || r.URL.Query().Get("filler") != lowerAddr(e.executor) {
					t.Error("wrong private lookup")
				}
				if !tc.available {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"permitSignature":"0x` + strings.Repeat("11", 32) + strings.Repeat("22", 32) + `1c"}`))
			}))
			defer endpoint.Close()
			e.permits = permittest.New(t, endpoint.URL, e.executor, reactor, tc.enabled)
			e.explicitSwaps = true
			syncCycle(t.Context(), e)
			if int(lookups.Load()) != tc.lookups || txm.calls != tc.sends {
				t.Fatalf("permit lookups %d, sends %d", lookups.Load(), txm.calls)
			}
			if txm.calls == 0 {
				return
			}
			req := txm.lastReq
			order := sampleOrder()
			ordinary, err := encodeFill(order, []byte{0xab, 0xcd}, directSwaps(baseFillPlan(), tIn, e.executor), nil, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			if req.To != e.executor {
				t.Fatal("wrong outer target")
			}
			if !tc.flagged {
				if !bytes.Equal(req.Data, ordinary) {
					t.Fatal("ordinary upgraded fill changed")
				}
				return
			}
			selector := crypto.Keccak256([]byte("fillWithPreCalls" + strings.TrimSuffix(strings.TrimPrefix(fillSignature, "fill"), ")") + ",(address,uint256,bytes,bool)[])"))[:4]
			if len(req.Data) < 4 || !bytes.Equal(req.Data[:4], selector) {
				t.Fatal("did not submit a typed permit fill")
			}
			args, err := executorABI.Methods["fillWithPreCalls"].Inputs.Unpack(req.Data[4:])
			if err != nil {
				t.Fatal(err)
			}
			got, err := executorABI.Methods["fill"].Inputs.Pack(args[:5]...)
			if err != nil || !bytes.Equal(ordinary[4:], got) {
				t.Fatalf("signed order or native calls changed: %v", err)
			}
			calls := *abi.ConvertType(args[5], new([]executor.IExecutorPreCall)).(*[]executor.IExecutorPreCall)
			if len(calls) != 1 || calls[0].Target != order.Request.TokenIn || calls[0].Value.Sign() != 0 || !calls[0].AllowFailure {
				t.Fatal("expected one optional, zero-value call to the input token")
			}
			data := calls[0].Data
			if len(data) != 4+32*7 || !bytes.Equal(data[:4], common.FromHex("0xd505accf")) {
				t.Fatal("incorrect ERC-2612 selector or payload")
			}
			values, err := erc20.NewERC20().GetABI().Methods["permit"].Inputs.Unpack(data[4:])
			if err != nil {
				t.Fatal(err)
			}
			if values[0] != order.Swapper || values[1] != reactor || values[2].(*big.Int).Cmp(order.Request.AmountIn) != 0 || values[3].(*big.Int).Cmp(order.Request.Deadline) != 0 ||
				values[4] != uint8(28) || values[5] != [32]byte(bytes.Repeat([]byte{0x11}, 32)) || values[6] != [32]byte(bytes.Repeat([]byte{0x22}, 32)) {
				t.Fatal("permit owner, spender, amount, deadline or signature mismatch")
			}
		})
	}
}
