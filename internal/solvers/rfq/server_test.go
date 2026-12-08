package rfq

import (
	"bytes"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-logr/logr"

	"github.com/symbioticfi/vault-solver/internal/observability"
)

const testSecret = "s3cr3t"

func testServer() *server {
	execAddr := common.HexToAddress("0x0000000000000000000000000000000000000010")
	clk := func() time.Time { return time.Unix(0, 0) }
	q := &quoteService{
		chainID:       1,
		resolveRoute:  testNativeQuoteRoute,
		executor:      execAddr,
		laneAvailable: func() bool { return true },
		strategy:      newDefaultTestStrategy(),
		strategyName:  defaultStrategyName,
		log:           logr.Discard(),
		now:           clk,
	}
	return &server{
		sharedSecret: testSecret, quotes: q,
		links: observability.NewSpanLinks(),
	}
}

func testNativeQuoteRoute(_, _, _ common.Address, _ int) (executor, account common.Address, ok bool) {
	return common.Address{}, vlt, true
}

func testConnectorQuoteRoute(executor common.Address) quoteRouteResolver {
	return func(_, _, _ common.Address, _ int) (common.Address, common.Address, bool) {
		return executor, vlt, true
	}
}

func validQuoteBody() quoteRequest {
	decimals := 18
	return quoteRequest{
		RequestID: "11111111-1111-4111-8111-111111111111", TokenInChainID: 1, TokenOutChainID: 1,
		Swapper: "0x0000000000000000000000000000000000000099",
		TokenIn: tIn.Hex(), TokenOut: tOut.Hex(),
		Amount: "1000000000000000000", Type: "EXACT_INPUT", Protocol: "v1", NumOutputs: 1,
		QuoteID: "22222222-2222-4222-8222-222222222222",
		Adapters: []quoteAdapter{{
			Adapter: vlt.Hex(), Asset: tOut.Hex(), AssetDecimals: 6,
			Price: "1000000000000000000", TokenInDecimals: &decimals,
			BlockNumber: "1", MaxAssets: "10000000", Discount: "0", DiscountPrecision: "1000000",
		}},
	}
}

func do(t *testing.T, h http.Handler, method, path, secret string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		r = bytes.NewReader(b)
	}
	req := httptest.NewRequestWithContext(t.Context(), method, path, r)
	if secret != "" {
		req.Header.Set(sharedSecretHeader, secret)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestServer_Health(t *testing.T) {
	rr := do(t, testServer().handler(), http.MethodGet, "/health", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("health = %d, want 200", rr.Code)
	}
}

func TestServer_QuoteAuth(t *testing.T) {
	h := testServer().handler()
	if rr := do(t, h, http.MethodPost, "/quote", "", validQuoteBody()); rr.Code != http.StatusForbidden {
		t.Fatalf("no secret = %d, want 403", rr.Code)
	}
	if rr := do(t, h, http.MethodPost, "/quote", "wrong", validQuoteBody()); rr.Code != http.StatusForbidden {
		t.Fatalf("wrong secret = %d, want 403", rr.Code)
	}
}

func TestServer_InternalQuotesRequireNoSharedSecret(t *testing.T) {
	srv := testServer()
	srv.sharedSecret = ""
	h := srv.handler()
	for _, secret := range []string{"", "old-secret"} {
		if rr := do(t, h, http.MethodPost, "/quote", secret, validQuoteBody()); rr.Code != http.StatusOK {
			t.Fatalf("internal quote = %d, want 200: %s", rr.Code, rr.Body.String())
		}
	}
}

func TestServer_QuoteOK(t *testing.T) {
	rr := do(t, testServer().handler(), http.MethodPost, "/quote", testSecret, validQuoteBody())
	if rr.Code != http.StatusOK {
		t.Fatalf("quote = %d, want 200 (body %s)", rr.Code, rr.Body.String())
	}
	var resp quoteResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.AmountOut != "1000000" { // 1.0 USDC oracle, no quote discount
		t.Fatalf("amountOut = %s, want 1000000", resp.AmountOut)
	}
	if strings.Contains(rr.Body.String(), "estimatedAmountOut") {
		t.Fatalf("direct quote unexpectedly returned an estimated output: %s", rr.Body.String())
	}
	if resp.Filler != "0x0000000000000000000000000000000000000010" {
		t.Fatalf("filler = %s, want lowercased executor", resp.Filler)
	}
}

func TestServer_QuoteOmitsRemovedFields(t *testing.T) {
	body := validQuoteBody()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	spec := do(t, testServer().handler(), http.MethodGet, "/openapi.json", "", nil)
	for _, field := range []string{"outputAsset", "outputAssetDecimals", "account", "recipeExecutor"} {
		if strings.Contains(string(raw), `"`+field+`"`) || strings.Contains(spec.Body.String(), `"`+field+`"`) {
			t.Fatalf("removed field %s remains on wire", field)
		}
	}
	if rr := do(t, testServer().handler(), http.MethodPost, "/quote", testSecret, body); rr.Code != http.StatusOK {
		t.Fatalf("asset-only quote=%d %s", rr.Code, rr.Body.String())
	}
}

func TestServer_QuotePricesEachEntryAtItsDiscount(t *testing.T) {
	discountID := "0x00000000000000000000000000000000000000000000000000000000000000ab"
	withDiscount := func(discount string, discountBacked bool) quoteRequest {
		body := validQuoteBody()
		body.Adapters[0].Discount = discount
		if discountBacked {
			body.Adapters[0].DiscountID = &discountID
		}
		return body
	}
	srv := testServer()
	srv.quotes.discountsEnabled = true
	for name, body := range map[string]quoteRequest{
		"signed discount": withDiscount("200", true),
		// A direct entry is bounded by the adapter minimum the backend read, when it is higher.
		"adapter minimum": withDiscount("200", false),
	} {
		rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, body)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: quote = %d, want 200 (body %s)", name, rr.Code, rr.Body.String())
		}
		var resp quoteResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: decode: %v", name, err)
		}
		if resp.AmountOut != "999800" { // floor(getAmountOut 1000000 * (1e6 - 200) / 1e6)
			t.Fatalf("%s: amountOut = %s, want the adapter payout 999800", name, resp.AmountOut)
		}
	}

	missing := map[string]any{}
	raw, err := json.Marshal(withDiscount("200", true))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &missing); err != nil {
		t.Fatal(err)
	}
	delete(missing["adapters"].([]any)[0].(map[string]any), "discount")
	for name, tc := range map[string]struct {
		body any
		want int
	}{
		"discount above 100%": {withDiscount("1000001", true), http.StatusBadRequest},
		"malformed discount":  {withDiscount("2%", true), http.StatusUnprocessableEntity},
		"missing discount":    {missing, http.StatusUnprocessableEntity},
	} {
		if got := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, tc.body); got.Code != tc.want {
			t.Fatalf("%s: code = %d, want %d", name, got.Code, tc.want)
		}
	}
}

func TestServer_QuoteSchemaValidation(t *testing.T) {
	// Huma validates the request against the struct tags and returns 422 (RFC 9457) on a schema violation.
	h := testServer().handler()
	cases := map[string]func(*quoteRequest){
		"bad protocol":         func(q *quoteRequest) { q.Protocol = "v2" },
		"bad type":             func(q *quoteRequest) { q.Type = "EXACT_OUTPUT" },
		"zero outputs":         func(q *quoteRequest) { q.NumOutputs = 0 },
		"bad swapper":          func(q *quoteRequest) { q.Swapper = "nope" },
		"bad amount":           func(q *quoteRequest) { q.Amount = "abc" },
		"bad adapter dec":      func(q *quoteRequest) { q.Adapters[0].AssetDecimals = 999 },
		"negative slippage":    func(q *quoteRequest) { q.MaxSlippageBps = new(int64(-1)) },
		"slippage above cap":   func(q *quoteRequest) { q.MaxSlippageBps = new(int64(501)) },
		"noncanonical minimum": func(q *quoteRequest) { q.MinimumAmountOut = new("0100") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			body := validQuoteBody()
			mutate(&body)
			if rr := do(t, h, http.MethodPost, "/quote", testSecret, body); rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("%s: code = %d, want 422", name, rr.Code)
			}
		})
	}
}

func TestServer_ServesOpenAPISpec(t *testing.T) {
	rr := do(t, testServer().handler(), http.MethodGet, "/openapi.json", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("/openapi.json = %d, want 200", rr.Code)
	}
	spec := rr.Body.String()
	for _, required := range []string{`"openapi"`, "/quote", `"amountOut"`, `"estimatedAmountOut"`, `"maxSlippageBps"`, `"minimumAmountOut"`, `"slippageTolerance"`} {
		if !strings.Contains(spec, required) {
			t.Fatalf("solver OpenAPI missing %s", required)
		}
	}
	if strings.Contains(spec, `"conversion"`) {
		t.Fatal("solver OpenAPI still exposes conversion metadata")
	}
}

func TestServer_QuoteRejectsConflictingSlippageControls(t *testing.T) {
	body := validQuoteBody()
	body.MaxSlippageBps, body.MinimumAmountOut = new(int64(0)), new("998000")
	rr := do(t, testServer().handler(), http.MethodPost, "/quote", testSecret, body)
	if rr.Code != http.StatusBadRequest || !strings.Contains(rr.Body.String(), "mutually exclusive") {
		t.Fatalf("private quote with conflicting controls = %d: %s", rr.Code, rr.Body.String())
	}
}

func TestServer_QuoteWrongChainNoContent(t *testing.T) {
	body := validQuoteBody()
	body.TokenInChainID = 2 // not our chain
	rr := do(t, testServer().handler(), http.MethodPost, "/quote", testSecret, body)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("wrong-chain quote = %d, want 204", rr.Code)
	}
}

func TestServer_QuoteBelowMinAmountNoContent(t *testing.T) {
	srv := testServer()
	body := validQuoteBody() // 1e18 of tIn
	srv.quotes.minAmountsIn = map[common.Address]*big.Int{
		tIn: mustBig(t, "2000000000000000000"),
	}
	if rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, body); rr.Code != http.StatusNoContent {
		t.Fatalf("below-minimum quote = %d, want 204 (body %s)", rr.Code, rr.Body.String())
	}

	// The same request at exactly the minimum is still quoted.
	srv.quotes.minAmountsIn = map[common.Address]*big.Int{tIn: mustBig(t, body.Amount)}
	if rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, body); rr.Code != http.StatusOK {
		t.Fatalf("at-minimum quote = %d, want 200 (body %s)", rr.Code, rr.Body.String())
	}
}

func TestServer_QuoteWhitelist(t *testing.T) {
	rogue := common.HexToAddress("0x00000000000000000000000000000000000000aa")
	rogueAdapter := validQuoteBody().Adapters[0]
	rogueAdapter.Adapter = rogue.Hex()
	cases := map[string]struct {
		whitelist adapterWhitelist
		adapters  []quoteAdapter // nil keeps validQuoteBody's single vlt adapter
		wantCode  int
	}{
		"drops non-whitelisted adapters": {
			whitelist: buildAdapterWhitelist(true, []recoveryVault{{Adapter: vlt}}),
			adapters:  append(validQuoteBody().Adapters, rogueAdapter),
			wantCode:  http.StatusOK,
		},
		"no whitelisted adapter declines": {
			whitelist: buildAdapterWhitelist(true, []recoveryVault{{Adapter: rogue}}),
			wantCode:  http.StatusNoContent,
		},
		"enabled with no vaults declines everything": { // fail closed
			whitelist: buildAdapterWhitelist(true, nil),
			wantCode:  http.StatusNoContent,
		},
		"disabled keeps all adapters": {
			whitelist: buildAdapterWhitelist(false, []recoveryVault{{Adapter: vlt}}),
			adapters:  []quoteAdapter{rogueAdapter}, // only a non-configured adapter: still quoted
			wantCode:  http.StatusOK,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := testServer()
			srv.quotes.whitelist = tc.whitelist
			body := validQuoteBody()
			if tc.adapters != nil {
				body.Adapters = tc.adapters
			}

			rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, body)
			if rr.Code != tc.wantCode {
				t.Fatalf("quote = %d, want %d (body %s)", rr.Code, tc.wantCode, rr.Body.String())
			}

			if tc.wantCode == http.StatusNoContent {
				return
			}
			var resp quoteResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode quote response: %v", err)
			}
			if resp.AmountOut == "" {
				t.Fatalf("quote response missing amountOut: %+v", resp)
			}
		})
	}
}

func TestServerConnectorDerivesLocalExecutor(t *testing.T) {
	srv := testServer()
	executor := common.HexToAddress("0x43")
	srv.quotes.discountsEnabled = true
	srv.quotes.resolveRoute = func(venue, _, asset common.Address, _ int) (common.Address, common.Address, bool) {
		return executor, vlt, venue == vlt && asset == tOut
	}
	body := validQuoteBody()
	id := "0x" + strings.Repeat("ab", 32)
	body.Adapters[0].DiscountID = &id
	body.Adapters[0].DiscountPrecision = "100000000"
	if rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, body); rr.Code != http.StatusOK {
		t.Fatalf("local recipe quote=%d %s", rr.Code, rr.Body.String())
	}
}

func TestQuoteRequiresCapacityObservationBlock(t *testing.T) {
	for name, block := range map[string]any{"missing": nil, "empty": "", "malformed": "0x7b"} {
		t.Run(name, func(t *testing.T) {
			encoded, err := json.Marshal(validQuoteBody())
			if err != nil {
				t.Fatal(err)
			}
			var body map[string]any
			if err := json.Unmarshal(encoded, &body); err != nil {
				t.Fatal(err)
			}
			adapter := body["adapters"].([]any)[0].(map[string]any)
			if block == nil {
				delete(adapter, "blockNumber")
			} else {
				adapter["blockNumber"] = block
			}
			rr := do(t, testServer().handler(), http.MethodPost, "/quote", testSecret, body)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422 for %s blockNumber: %s", rr.Code, name, rr.Body.String())
			}
		})
	}
}

func TestServerNativeQuoteRequiresExplicitPrecision(t *testing.T) {
	for _, precision := range []string{"", "100000000", "10000"} {
		t.Run("precision_"+precision, func(t *testing.T) {
			body := validQuoteBody()
			body.Adapters[0].DiscountPrecision = precision
			rr := do(t, testServer().handler(), http.MethodPost, "/quote", testSecret, body)
			want := http.StatusUnprocessableEntity
			if precision == "100000000" {
				want = http.StatusBadRequest
			}
			if rr.Code != want {
				t.Fatalf("status = %d, want %d: %s", rr.Code, want, rr.Body.String())
			}
		})
	}
}
