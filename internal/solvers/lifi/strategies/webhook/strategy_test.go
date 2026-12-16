package webhookstrategy

import (
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/solvers/lifi/strategies/types"
	"github.com/symbioticfi/vault-solver/internal/testutil"
	"github.com/symbioticfi/vault-solver/internal/webhook"
)

func TestWebhookStrategyDelegatesQuotesAndFill(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	solver := common.HexToAddress("0x1111111111111111111111111111111111111111")
	tokenIn := common.HexToAddress("0x2222222222222222222222222222222222222222")
	tokenOut := common.HexToAddress("0x3333333333333333333333333333333333333333")
	adapter := common.HexToAddress("0x4444444444444444444444444444444444444444")
	route := liquidlane.Route{
		ID: "route-1", CapacityID: "capacity-1", Adapter: adapter,
		TokenIn: tokenIn, TokenOut: tokenOut, TokenInDecimals: 6, TokenOutDecimals: 6,
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case decideQuotesRoute:
			testutil.WriteJSON(t, w, types.QuoteOutput{Quotes: []types.Quote{{
				FromAsset: tokenIn, ToAsset: tokenOut, FromDecimals: 6, ToDecimals: 6,
				Ranges: []types.QuoteRange{{MinAmount: big.NewInt(1), MaxAmount: big.NewInt(100), Quote: "1"}},
				Expiry: now.Add(30 * time.Second).Unix(),
			}}})
		case decideFillRoute:
			testutil.WriteJSON(t, w, types.FillPlan{Routes: []types.FillRoute{{
				RouteID: "route-1", AmountIn: big.NewInt(100), ExpectedAmountOut: big.NewInt(100),
				MinAmountOut: big.NewInt(90), ReservedAmountOut: big.NewInt(100),
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := webhook.NewClient(webhook.Config{URL: server.URL, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	strategy := New(client)
	inventory := liquidlane.Inventory{Route: route, MaxAssets: big.NewInt(100), MaxRate: big.NewInt(1)}
	quotes, err := strategy.DecideQuotes(t.Context(), types.QuoteInput{
		Solver: solver, Inventory: []liquidlane.Inventory{inventory}, ServerTime: now, QuoteExpiresAt: now.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("DecideQuotes: %v", err)
	}
	if len(quotes.Quotes) != 1 || quotes.Quotes[0].ExclusiveFor != solver {
		t.Fatalf("quotes = %+v", quotes.Quotes)
	}
	plan, err := strategy.DecideFill(t.Context(), types.FillInput{
		TokenIn: tokenIn, TokenOut: tokenOut, AmountIn: big.NewInt(100), OutputAmount: big.NewInt(90),
		Quotes: []liquidlane.FillQuote{{
			Inventory: inventory, AmountIn: big.NewInt(100), MaxAmountOut: big.NewInt(100),
		}},
	})
	if err != nil {
		t.Fatalf("DecideFill: %v", err)
	}
	if plan == nil || len(plan.Routes) != 1 || plan.Routes[0].RouteID != route.ID {
		t.Fatalf("plan = %+v", plan)
	}
}

func TestWebhookStrategyClassifiesFillHTTPFailures(t *testing.T) {
	tests := []struct {
		name          string
		statusCode    int
		body          string
		wantPermanent bool
	}{
		{name: "bad request", statusCode: http.StatusBadRequest, body: "invalid fill input", wantPermanent: true},
		{name: "unprocessable entity", statusCode: http.StatusUnprocessableEntity, body: "unsupported order", wantPermanent: true},
		{name: "unauthorized", statusCode: http.StatusUnauthorized, body: "bad credentials"},
		{name: "forbidden", statusCode: http.StatusForbidden, body: "forbidden"},
		{name: "not found", statusCode: http.StatusNotFound, body: "route unavailable"},
		{name: "request timeout", statusCode: http.StatusRequestTimeout, body: "timeout"},
		{name: "too many requests", statusCode: http.StatusTooManyRequests, body: "retry later"},
		{name: "server error", statusCode: http.StatusInternalServerError, body: "boom"},
		{name: "decode error", statusCode: http.StatusOK, body: `{`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.statusCode)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer server.Close()
			client, err := webhook.NewClient(webhook.Config{URL: server.URL, Timeout: time.Second})
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}

			_, err = New(client).DecideFill(t.Context(), types.FillInput{})
			if err == nil {
				t.Fatal("DecideFill error = nil, want webhook failure")
			}
			if got := types.IsPermanentFillDecisionError(err); got != tt.wantPermanent {
				t.Fatalf("permanent = %v, want %v (error: %v)", got, tt.wantPermanent, err)
			}
		})
	}
}

func TestWebhookStrategyKeepsFillTransportFailureTransient(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	client, err := webhook.NewClient(webhook.Config{URL: server.URL, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	server.Close()

	_, err = New(client).DecideFill(t.Context(), types.FillInput{})
	if err == nil {
		t.Fatal("DecideFill error = nil, want transport failure")
	}
	if types.IsPermanentFillDecisionError(err) {
		t.Fatalf("transport failure was marked permanent: %v", err)
	}
}

func TestWebhookStrategyNamesNullFillPlan(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("null"))
	}))
	defer server.Close()
	client, err := webhook.NewClient(webhook.Config{URL: server.URL, Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	plan, err := New(client).DecideFill(t.Context(), types.FillInput{})
	if plan != nil || !errors.Is(err, types.ErrFillDeclined) || !strings.Contains(err.Error(), "returned a null plan") {
		t.Fatalf("DecideFill = %+v, %v; want ErrFillDeclined naming the null plan", plan, err)
	}
}
