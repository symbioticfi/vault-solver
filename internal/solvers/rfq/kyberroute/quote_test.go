package kyberroute

import (
	"bytes"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/symbioticfi/vault-solver/api/bindings/kyberswap/router"
	"github.com/symbioticfi/vault-solver/api/kyberswap"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/settlementroute"
)

const (
	rwaTest           = "0x238a700eD6165261Cf8b2e544ba797BC11e466Ba"
	usdcTest          = "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48"
	usdtTest          = "0xdAC17F958D2ee523a2206206994597C13D831ec7"
	routerTest        = "0x6131B5fae19EA4f9D964eAc0408E4408b66337b5"
	executorTest      = "0x62A619CFFCcd9fFa4D5748d32b5033c375Df895E"
	kyberExecutorTest = "0x8F10B468b06c6FD214B65F87778827F7D113f996"
)

func testConfig(endpoint string) *Config {
	return &Config{
		URL: endpoint, ClientID: "symbiotic-quote-test", Router: routerTest, SwapExecutor: kyberExecutorTest,
		TimeoutMS: 1000, RouteTTLMS: 30000,
		Pairs: []Pair{{TokenIn: rwaTest, SettlementToken: usdcTest, TokenOut: usdtTest, AutoSlippageBps: 5}},
	}
}

func testClient(t *testing.T, endpoint string) *Client {
	t.Helper()
	client, err := New(testConfig(endpoint), common.HexToAddress(executorTest), ethereumMainnet)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func fromFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func fixtureBuild(t *testing.T) kyberswap.BuildRouteSuccess {
	t.Helper()
	var build kyberswap.BuildRouteSuccess
	if err := json.Unmarshal(fromFixture(t, "mainnet-build.json"), &build); err != nil {
		t.Fatal(err)
	}
	return build
}

func parsedCall(t *testing.T, hexData string) router.MetaAggregationRouterV2SwapExecutionParams {
	t.Helper()
	data, err := hexutil.Decode(hexData)
	if err != nil {
		t.Fatal(err)
	}
	call, err := decodeSwap(data)
	if err != nil {
		t.Fatal(err)
	}
	return call
}

func TestQuotesPreservesRouteSummaryAndSelectsSlippage(t *testing.T) {
	// Fixture is the provider's Ethereum 5090 USDC -> USDT quote. Add an
	// opaque integer not representable by float64 to detect lossy re-encoding.
	routeJSON := bytes.Replace(fromFixture(t, "mainnet-route.json"), []byte(`"checksum":`), []byte(`"opaque":9007199254740993123,"checksum":`), 1)
	var route kyberswap.GetRouteSuccess
	if err := json.Unmarshal(routeJSON, &route); err != nil {
		t.Fatal(err)
	}
	var expectedRaw bytes.Buffer
	if err := json.Compact(&expectedRaw, route.Data.RouteSummary); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		bps       int64
		requested settlementroute.Terms
		wantErr   string
		noBuild   bool
	}{
		{name: "stable pair tolerance", bps: 5},
		{name: "manual override", bps: 37, requested: settlementroute.Terms{MaxSlippageBps: new(int64(37))}},
		{name: "manual zero", requested: settlementroute.Terms{MaxSlippageBps: new(int64(0))}},
		{name: "captured live payload", bps: 50},
		{name: "tightens for signed minimum", bps: 2, requested: settlementroute.Terms{Minimum: big.NewInt(5091000000)}},
		{name: "exact signed minimum", requested: settlementroute.Terms{Minimum: big.NewInt(5092191879)}},
		{name: "signed minimum allows at most 5 percent", bps: 500, requested: settlementroute.Terms{Minimum: big.NewInt(4810000000)}},
		{name: "build price worsens below signed minimum", requested: settlementroute.Terms{Minimum: big.NewInt(5092191880)}, wantErr: "build minimum 5092191879 is below required signed output 5092191880"},
		{name: "discovery cannot meet signed minimum", requested: settlementroute.Terms{Minimum: big.NewInt(5092191881)}, wantErr: "route estimate 5092191880 is below required signed output 5092191881", noBuild: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build := fixtureBuild(t)
			call := parsedCall(t, build.Data.Data)
			estimate, _ := positiveAmount(build.Data.AmountOut)
			floor := new(big.Int).Mul(estimate, big.NewInt(basisPoints-tc.bps))
			floor.Quo(floor, big.NewInt(basisPoints))
			if tc.bps != 50 {
				call.Desc.MinReturnAmount = floor
				build.Data.Data = hexutil.Encode(routerBinding.PackSwap(call))
			}
			now := time.Unix(1796653312, 0)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if got := r.Header.Get("X-Client-Id"); got != "symbiotic-quote-test" {
					t.Errorf("client id = %q", got)
				}
				switch r.URL.Path {
				case "/swap/ethereum/api/v1/routes":
					q := r.URL.Query()
					if r.Method != http.MethodGet || q.Get("excludeRFQSources") != "true" || q.Get("gasInclude") != "true" ||
						q.Get("amountIn") != "5090000000" || !matchesAddress(q.Get("tokenIn"), common.HexToAddress(usdcTest)) ||
						!matchesAddress(q.Get("tokenOut"), common.HexToAddress(usdtTest)) {
						t.Errorf("unexpected route request: %s %s", r.Method, r.URL)
					}
					if _, err := w.Write(routeJSON); err != nil {
						t.Error(err)
					}
				case "/swap/ethereum/api/v1/route/build":
					if tc.noBuild {
						t.Error("built route when its estimate was below the required minimum")
					}
					assertBuildRequest(t, r, expectedRaw.Bytes(), tc.bps, now.Add(30*time.Second))
					if err := json.NewEncoder(w).Encode(build); err != nil {
						t.Error(err)
					}
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			config := testConfig(server.URL + "/swap/")
			if tc.bps == 50 {
				config.Pairs[0].AutoSlippageBps = tc.bps
			}
			client, err := New(config, common.HexToAddress(executorTest), ethereumMainnet)
			if err != nil {
				t.Fatal(err)
			}
			client.now = func() time.Time { return now }
			quotes, err := client.Quotes(t.Context(), common.HexToAddress(usdcTest), common.HexToAddress(usdtTest), big.NewInt(5090000000), tc.requested)
			if tc.wantErr != "" {
				if len(quotes) != 0 || err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("quotes = %v, error = %v, want %s", quotes, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(quotes) != 1 || quotes[0].Minimum.Cmp(floor) != 0 || quotes[0].EstimatedAmountOut != "5092191879" ||
				quotes[0].Router != common.HexToAddress(routerTest) || !quotes[0].ValidUntil.Equal(now.Add(30*time.Second)) ||
				quotes[0].SlippageTolerance != float64(tc.bps)/100 {
				t.Fatalf("unexpected quotes: %+v", quotes)
			}
		})
	}
}

func assertBuildRequest(t *testing.T, request *http.Request, route json.RawMessage, bps int64, deadline time.Time) {
	t.Helper()
	var body kyberswap.BuildRoutePostBody
	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		t.Error(err)
		return
	}
	if _, hasSlippage := body.GetSlippageToleranceOk(); !hasSlippage || request.Method != http.MethodPost || !bytes.Equal(body.RouteSummary, route) ||
		body.Sender != executorTest || body.Recipient != executorTest || body.GetDeadline() != deadline.Unix() ||
		body.GetSlippageTolerance() != float32(bps) || body.GetIgnoreCappedSlippage() || body.GetEnableGasEstimation() {
		t.Errorf("unexpected route build: %s %s, route summary preserved %t, sender %s, recipient %s, deadline %d, slippage %v",
			request.Method, request.URL, bytes.Equal(body.RouteSummary, route), body.Sender, body.Recipient, body.GetDeadline(), body.GetSlippageTolerance())
	}
}

func TestValidateBuildRejectsUnsafeCalldata(t *testing.T) {
	client := testClient(t, "https://example.com/swap")
	trade := terms{from: common.HexToAddress(usdcTest), to: common.HexToAddress(usdtTest), amount: big.NewInt(5090000000), bps: 50}
	for _, tc := range []struct {
		name   string
		match  string
		mutate func(*router.MetaAggregationRouterV2SwapExecutionParams)
	}{
		{"target", "swap target/approve target", func(s *router.MetaAggregationRouterV2SwapExecutionParams) { s.CallTarget = common.Address{} }},
		{"approve target", "swap target/approve target", func(s *router.MetaAggregationRouterV2SwapExecutionParams) { s.ApproveTarget = s.CallTarget }},
		{"partial fill", "flags 513", func(s *router.MetaAggregationRouterV2SwapExecutionParams) { s.Desc.Flags.SetInt64(513) }},
		{"output token", "swap tokens", func(s *router.MetaAggregationRouterV2SwapExecutionParams) { s.Desc.DstToken = s.Desc.SrcToken }},
		{"recipient", "recipient and amount", func(s *router.MetaAggregationRouterV2SwapExecutionParams) { s.Desc.DstReceiver = common.Address{} }},
		{"amount", "recipient and amount", func(s *router.MetaAggregationRouterV2SwapExecutionParams) { s.Desc.Amount.SetInt64(5) }},
		{"receivers", "source receivers", func(s *router.MetaAggregationRouterV2SwapExecutionParams) {
			s.Desc.SrcReceivers = append(s.Desc.SrcReceivers, s.CallTarget)
		}},
		{"transfer amount", "source receivers", func(s *router.MetaAggregationRouterV2SwapExecutionParams) { s.Desc.SrcAmounts[0].SetInt64(100) }},
		{"permit", "permit bytes", func(s *router.MetaAggregationRouterV2SwapExecutionParams) { s.Desc.Permit = []byte{1} }},
		{"fees", "fee receivers", func(s *router.MetaAggregationRouterV2SwapExecutionParams) {
			s.Desc.FeeReceivers = []common.Address{s.CallTarget}
		}},
		{"minimum below rounded cap", "minimum 5066730918", func(s *router.MetaAggregationRouterV2SwapExecutionParams) {
			s.Desc.MinReturnAmount.SetInt64(5066730918)
		}},
		{"minimum above estimate", "minimum 5092191880", func(s *router.MetaAggregationRouterV2SwapExecutionParams) {
			s.Desc.MinReturnAmount.SetInt64(5092191880)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixtureBuild(t).Data
			call := parsedCall(t, b.Data)
			tc.mutate(&call)
			b.Data = hexutil.Encode(routerBinding.PackSwap(call))
			if _, err := client.validateBuild(&b, trade); err == nil || !strings.Contains(err.Error(), tc.match) {
				t.Fatalf("error = %v, want %q", err, tc.match)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		match  string
		mutate func(*kyberswap.BuildRouteSuccessData)
	}{
		{"transaction value", "router, value and input", func(b *kyberswap.BuildRouteSuccessData) { b.TransactionValue = "1" }},
		{"router", "router, value and input", func(b *kyberswap.BuildRouteSuccessData) { b.RouterAddress = executorTest }},
		{"selector", "selector 00000000", func(b *kyberswap.BuildRouteSuccessData) { b.Data = "0x00000000" + b.Data[10:] }},
		{"trailing byte", "not canonical", func(b *kyberswap.BuildRouteSuccessData) { b.Data += "00" }},
		{"noncanonical estimate", "not a positive uint256", func(b *kyberswap.BuildRouteSuccessData) { b.AmountOut = "0" + b.AmountOut }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := fixtureBuild(t).Data
			tc.mutate(&b)
			if _, err := client.validateBuild(&b, trade); err == nil || !strings.Contains(err.Error(), tc.match) {
				t.Fatalf("error = %v, want %q", err, tc.match)
			}
		})
	}
}

func TestQuoteDeclinesMalformedOrExpiredRoutes(t *testing.T) {
	route := fromFixture(t, "mainnet-route.json")
	build := fromFixture(t, "mainnet-build.json")
	for _, tc := range []struct {
		name          string
		discoveryBody []byte
		buildBody     []byte
		discoveryCode int
		expired       bool
		want          string
	}{
		{name: "null discovery", discoveryBody: []byte("null"), buildBody: build, want: "discovery returned a null response"},
		{name: "null build", discoveryBody: route, buildBody: []byte("null"), want: "build returned a null response"},
		{name: "rate limited", discoveryCode: http.StatusTooManyRequests, want: "discovery returned HTTP 429"},
		{name: "expired after build", discoveryBody: route, buildBody: build, expired: true, want: "is not later than current time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				body := tc.buildBody
				if r.Method == http.MethodGet {
					if tc.discoveryCode != 0 {
						w.WriteHeader(tc.discoveryCode)
						return
					}
					body = tc.discoveryBody
				}
				if _, err := w.Write(body); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(server.Close)
			config := testConfig(server.URL)
			config.Pairs[0].AutoSlippageBps = 50
			client, err := New(config, common.HexToAddress(executorTest), ethereumMainnet)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Unix(1796653312, 0)
			var clockReads atomic.Int64
			client.now = func() time.Time {
				if clockReads.Add(1) > 1 && tc.expired {
					return now.Add(30 * time.Second)
				}
				return now
			}
			quotes, err := client.Quotes(t.Context(), common.HexToAddress(usdcTest), common.HexToAddress(usdtTest), big.NewInt(5090000000), settlementroute.Terms{})
			if len(quotes) != 0 || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("quotes = %v, error = %v, want %s", quotes, err, tc.want)
			}
		})
	}
}
