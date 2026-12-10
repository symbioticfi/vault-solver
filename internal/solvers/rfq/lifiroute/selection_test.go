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

var secondExchange = ExchangePolicy{
	Exchange: "nordstern", SwapTarget: "0xa929c559E5e6537359680F39CB4E3708E1a14dd1",
	SwapSpender: "0xa929c559E5e6537359680F39CB4E3708E1a14dd1", SwapSelector: "0x3f0bde25",
}

func TestSelectExchange(t *testing.T) {
	raw, err := os.ReadFile("testdata/mainnet-paraswap.json")
	mustNoError(t, err)

	for _, tc := range []struct {
		name, firstFault, secondFault string
		higher                        bool
		want                          string
	}{
		{name: "higher validated floor", higher: true, want: "nordstern"},
		{name: "invalid higher target", higher: true, secondFault: "target", want: "paraswap"},
		{name: "conditional higher settlement", higher: true, secondFault: "conditional", want: "paraswap"},
		{name: "slow higher response", higher: true, secondFault: "timeout", want: "paraswap"},
		{name: "provider unavailable", firstFault: "http", want: "nordstern"},
		{name: "equal floors use configured order", firstFault: "delay", want: "paraswap"},
		{name: "no candidates", firstFault: "http", secondFault: "conditional"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := venueFixture(t, raw, "paraswap", tc.firstFault, false)
			second := venueFixture(t, raw, "nordstern", tc.secondFault, tc.higher)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				venue := req.URL.Query().Get("allowExchanges")
				got, fault := second, tc.secondFault
				switch venue {
				case "paraswap":
					got, fault = first, tc.firstFault
				case "nordstern":
				default:
					t.Errorf("allowExchanges = %q, want a single configured tool", venue)
					http.Error(w, "invalid venue", http.StatusBadRequest)
					return
				}
				if fault == "timeout" {
					<-req.Context().Done()
					return
				}
				if fault == "delay" {
					time.Sleep(30 * time.Millisecond)
				}
				if fault == "http" {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(got); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(server.Close)
			cfg := &Config{
				URL: server.URL, Router: routerTest, FeeForwarder: feeTest, TimeoutMS: 300, RouteTTLMS: 30_000,
				Pairs: []Pair{{TokenIn: rwaTest, SettlementToken: settlementTest, TokenOut: destinationTest}},
				Exchanges: []ExchangePolicy{
					{Exchange: "paraswap", SwapTarget: dexTest, SwapSpender: dexTest, SwapSelector: "0xe3ead59e"},
					secondExchange,
				},
			}
			client, err := New(cfg, common.HexToAddress(executorTest), 1)
			mustNoError(t, err)
			routes, err := client.Quotes(t.Context(), common.HexToAddress(settlementTest), common.HexToAddress(destinationTest), big.NewInt(5090000000), settlementroute.Terms{})
			if tc.want == "" {
				if err == nil || !strings.Contains(err.Error(), "paraswap") ||
					!strings.Contains(err.Error(), "nordstern") || !strings.Contains(err.Error(), "atomic") {
					t.Fatalf("error = %v, want both rejected exchanges", err)
				}
				return
			}
			mustNoError(t, err)
			got := routes[0]
			mustEqual(t, tc.want, got.Exchange)
			minimum := "5054608483"
			if tc.higher && tc.want == "nordstern" {
				minimum = "5054608484"
			}
			mustEqual(t, minimum, got.Minimum.String())
		})
	}
}

func venueFixture(t *testing.T, raw []byte, venue, fault string, higher bool) map[string]any {
	t.Helper()
	var body map[string]any
	mustNoError(t, json.Unmarshal(raw, &body))
	if venue == "nordstern" {
		body["tool"] = venue
		body["includedSteps"].([]any)[1].(map[string]any)["tool"] = venue
	}
	tx := body["transactionRequest"].(map[string]any)
	data := tx["data"].(string)
	if venue == "nordstern" {
		data = strings.ReplaceAll(data, strings.ToLower(dexTest[2:]), strings.ToLower(secondExchange.SwapTarget[2:]))
		data = strings.Replace(data, "e3ead59e", secondExchange.SwapSelector[2:], 1)
	}
	if fault == "target" {
		data = strings.Replace(data, strings.ToLower(secondExchange.SwapTarget[2:]), strings.ToLower(executorTest[2:]), 1)
	}
	commitment := body["routeSlippage"].(map[string]any)
	if fault == "conditional" {
		commitment["settlement"] = "conditional"
	}
	if higher {
		commitment["minimumToAmount"] = "5054608484"
		commitment["checkpoints"].([]any)[0].(map[string]any)["minimumAmount"] = "5054608484"
		body["estimate"].(map[string]any)["toAmountMin"] = "5054608484"
		data = strings.Replace(data, "12d473463", "12d473464", 1)
	}
	tx["data"] = data
	return body
}

func TestExchangePolicyValidation(t *testing.T) {
	legacy := ExchangePolicy{Exchange: "paraswap", SwapTarget: dexTest, SwapSpender: dexTest, SwapSelector: "0xe3ead59e"}
	for _, tc := range []struct {
		name string
		edit func(*Config)
		want string
	}{
		{name: "legacy", edit: func(cfg *Config) {
			cfg.Exchanges = nil
			cfg.Exchange, cfg.SwapTarget, cfg.SwapSpender, cfg.SwapSelector = legacy.Exchange, legacy.SwapTarget, legacy.SwapSpender, legacy.SwapSelector
		}},
		{name: "empty list", edit: func(cfg *Config) {
			cfg.Exchanges = []ExchangePolicy{}
		}, want: "needs 1 to 8"},
		{name: "mixed config", edit: func(cfg *Config) {
			cfg.Exchange = legacy.Exchange
		}, want: "cannot be combined"},
		{name: "duplicate tools", edit: func(cfg *Config) {
			cfg.Exchanges[1].Exchange = "PARASWAP"
		}, want: "duplicate"},
		{name: "missing policy", edit: func(cfg *Config) {
			cfg.Exchanges[1].SwapSelector = "0x00"
		}, want: "4-byte selector"},
		{name: "unsafe tool name", edit: func(cfg *Config) {
			cfg.Exchanges[1].Exchange = "paraswap,nordstern"
		}, want: "invalid lifiRouting exchange name"},
		{name: "routing token alias", edit: func(cfg *Config) {
			cfg.Exchanges[1].SwapSpender = settlementTest
		}, want: "routing contract"},
		{name: "forwarder swap target alias", edit: func(cfg *Config) {
			cfg.Exchanges[1].SwapTarget = feeTest
		}, want: "must differ from"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{
				URL: "https://li.quest", Router: routerTest, FeeForwarder: feeTest, TimeoutMS: 300, RouteTTLMS: 30_000,
				Pairs:     []Pair{{TokenIn: rwaTest, SettlementToken: settlementTest, TokenOut: destinationTest}},
				Exchanges: []ExchangePolicy{legacy, secondExchange},
			}
			tc.edit(cfg)
			client, err := New(cfg, common.HexToAddress(executorTest), 1)
			if tc.want == "" {
				mustNoError(t, err)
				mustEqual(t, 1, len(client.exchanges))
				mustEqual(t, legacy.Exchange, client.exchanges[0].name)
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
