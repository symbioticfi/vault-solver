package lifiroute

import (
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/settlementroute"
)

const (
	executorTest    = "0x0fa432fab311e8f0c8f26e8b63d4d376f5e59ee1"
	rwaTest         = "0x238a700eD6165261Cf8b2e544ba797BC11e466Ba"
	settlementTest  = "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48"
	destinationTest = "0xdAC17F958D2ee523a2206206994597C13D831ec7"
	routerTest      = "0x1231DEB6f5749EF6cE6943a275A1D3E7486F4EaE"
	feeTest         = "0xDe2b920506EE931a6A2ABDF566526220214FBbAE"
	dexTest         = "0x6A000F20005980200259B80c5102003040001068"
)

func TestExecutableQuote(t *testing.T) {
	source, err := os.ReadFile("testdata/mainnet-paraswap.json")
	mustNoError(t, err)

	type change struct {
		path  []string
		value any
	}
	routerData := func(clobber, replacement string) change {
		return change{[]string{"transactionRequest", "data"}, func(value string) string {
			return strings.Replace(value, strings.ToLower(clobber), strings.ToLower(replacement), 1)
		}}
	}
	for _, test := range []struct {
		name       string
		integrator string
		change     change
		delay      time.Duration
		want       string
		requested  settlementroute.Terms
		slippage   string
		percent    float64
	}{
		{name: "auto"},
		{name: "auto accepts precise provider slippage", change: change{[]string{"routeSlippage", "slippage"}, "0.005000001"}, percent: 0.5000001},
		{name: "auto with configured integrator", integrator: "symbiotic-test"},
		{name: "manual accepts tighter provider tolerance", requested: settlementroute.Terms{MaxSlippageBps: new(int64(80))}, slippage: "0.008"},
		{name: "manual rejects looser provider tolerance", requested: settlementroute.Terms{MaxSlippageBps: new(int64(37))}, slippage: "0.0037", want: "exceeds allowed slippage of 37 bps"},
		{name: "explicit zero", requested: settlementroute.Terms{MaxSlippageBps: new(int64(0))}, slippage: "0", want: "exceeds allowed slippage of 0 bps"},
		{name: "signed minimum supported", requested: settlementroute.Terms{Minimum: big.NewInt(5054608483)}},
		{name: "signed minimum unsupported", requested: settlementroute.Terms{Minimum: big.NewInt(5054608484)}, want: "minimum 5054608483 is below required signed output 5054608484"},
		{name: "auto cap exceeded by fractional basis point", change: change{[]string{"routeSlippage", "slippage"}, "0.050000001"}, want: "exceeds allowed slippage of 500 bps"},
		{name: "invalid decimal", change: change{[]string{"routeSlippage", "slippage"}, "1/200"}, want: "decimal fraction"},
		{name: "wrong approval", change: change{[]string{"estimate", "approvalAddress"}, dexTest}, want: "approvalAddress"},
		{name: "wrong receiver", change: change{[]string{"action", "toAddress"}, dexTest}, want: "toAddress"},
		{name: "wrong chain", change: change{[]string{"transactionRequest", "chainId"}, 10}, want: "transaction chain"},
		{name: "wrong minimum", change: change{[]string{"estimate", "toAmountMin"}, "1"}, want: "minimum"},
		{name: "wrong estimated output", change: change{[]string{"estimate", "toAmount"}, "5080008526"}, want: "disagree with commitment"},
		{name: "cross-chain settlement", change: change{[]string{"routeSlippage", "settlement"}, "non-atomic"}, want: "atomic"},
		{name: "wrong selector", change: change{[]string{"transactionRequest", "data"}, "0xdeadbeef"}, want: "selector"},
		{name: "embedded fee forwarder", change: routerData(feeTest[2:], dexTest[2:]), want: "fee step"},
		{name: "embedded dex target", change: routerData(dexTest[2:], feeTest[2:]), want: "swap call"},
		{name: "embedded output token", change: routerData(destinationTest[2:], settlementTest[2:]), want: "calldata pair"},
		{name: "embedded minimum", change: routerData("12d473463", "12d473462"), want: "calldata receiver/minimum"},
		{name: "native value", change: change{[]string{"transactionRequest", "value"}, "0x01"}, want: "value"},
		{name: "expired response", delay: 31 * time.Second, want: "expired"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var payload map[string]any
			mustNoError(t, json.Unmarshal(source, &payload))
			if len(test.change.path) == 2 {
				parent, ok := payload[test.change.path[0]].(map[string]any)
				if !ok {
					t.Fatal("invalid test quote payload")
				}
				key := test.change.path[1]
				if transform, isTransform := test.change.value.(func(string) string); isTransform {
					old, isString := parent[key].(string)
					if !isString || transform(old) == old {
						t.Fatal("fixture transform did not change calldata")
					}
					parent[key] = transform(old)
				} else {
					parent[key] = test.change.value
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				assertQuery(t, req, test.integrator, test.slippage)
				if err := json.NewEncoder(w).Encode(payload); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(server.Close)

			client, err := New(&Config{
				URL: server.URL, Router: routerTest, FeeForwarder: feeTest,
				Exchange: "paraswap", SwapTarget: dexTest, SwapSpender: dexTest, SwapSelector: "0xe3ead59e",
				Integrator: test.integrator, RouteTTLMS: 30000, TimeoutMS: 2500,
				Pairs: []Pair{{TokenIn: rwaTest, SettlementToken: settlementTest, TokenOut: destinationTest}},
			}, common.HexToAddress(executorTest), 1)
			mustNoError(t, err)
			settlement, enabled := client.Settlement(common.HexToAddress(rwaTest), common.HexToAddress(destinationTest))
			if !enabled {
				t.Fatal("pair was disabled")
			}
			mustEqual(t, common.HexToAddress(settlementTest), settlement)
			now := time.Unix(1800000000, 0)
			clockCalls := 0
			client.now = func() time.Time {
				clockCalls++
				if clockCalls == 1 {
					return now
				}
				return now.Add(test.delay)
			}

			routes, err := client.Quotes(t.Context(), settlement, common.HexToAddress(destinationTest), big.NewInt(5090000000), test.requested)
			if test.want != "" {
				if err == nil || !strings.Contains(err.Error(), test.want) {
					t.Fatalf("quote error = %v, want %q", err, test.want)
				}
				return
			}
			mustNoError(t, err)
			mustEqual(t, 1, len(routes))
			quote := routes[0]
			mustEqual(t, "paraswap", quote.Exchange)
			mustEqual(t, "5054608483", quote.Minimum.String())
			mustEqual(t, "5080008525", quote.EstimatedAmountOut)
			percent := 0.5
			if test.percent != 0 {
				percent = test.percent
			}
			mustEqual(t, percent, quote.SlippageTolerance)
			mustEqual(t, common.HexToAddress(routerTest), quote.Router)
			mustEqual(t, now.Add(30*time.Second), quote.ValidUntil)
		})
	}
}

func assertQuery(t *testing.T, req *http.Request, integrator, slippage string) {
	t.Helper()
	query := req.URL.Query()
	for key, value := range map[string]string{
		"fromChain": "1", "toChain": "1", "fromToken": settlementTest, "toToken": destinationTest,
		"fromAmount": "5090000000", "fromAddress": executorTest, "toAddress": executorTest,
		"slippageScope": "route", "allowExchanges": "paraswap", "slippage": slippage, "integrator": integrator,
	} {
		if !strings.EqualFold(query.Get(key), value) || query.Has(key) != (value != "") {
			t.Errorf("%s = %q, want %q", key, query.Get(key), value)
		}
	}
	if req.URL.Path != "/v1/quote" {
		t.Errorf("path = %q, want /v1/quote", req.URL.Path)
	}
}

func mustNoError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustEqual[T comparable](t *testing.T, want, actual T) {
	t.Helper()
	if want != actual {
		t.Fatalf("got %v, want %v", actual, want)
	}
}
