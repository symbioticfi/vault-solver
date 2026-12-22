package rfq

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"gopkg.in/yaml.v3"
)

func parseCfg(t *testing.T, body string) (*Config, error) {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return parseConfig(*doc.Content[0])
}

const minimalConfig = `
backendUrl: https://rfq-backend.example
backendSharedSecretEnv: RFQ_BACKEND_SHARED_SECRET
executor: "0x0000000000000000000000000000000000000010"
`

// oneAdapter is appended to make an external-mode config valid; external requires at least one adapter.
const oneAdapter = "adapters:\n  - \"0x0000000000000000000000000000000000000042\"\n"

func TestParseConfig_Defaults(t *testing.T) {
	cfg, err := parseCfg(t, minimalConfig+oneAdapter)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.ListenAddr != defaultListenAddr {
		t.Fatalf("listenAddr = %q, want %q", cfg.ListenAddr, defaultListenAddr)
	}
	if cfg.PollInterval != defaultPollInterval {
		t.Fatalf("pollInterval = %s, want %s", cfg.PollInterval, defaultPollInterval)
	}
	if cfg.QuoteTimeout != defaultQuoteTimeout {
		t.Fatalf("quoteTimeout = %s, want %s", cfg.QuoteTimeout, defaultQuoteTimeout)
	}
	if cfg.OrderLimit != defaultOrderLimit {
		t.Fatalf("orderLimit = %d, want %d", cfg.OrderLimit, defaultOrderLimit)
	}
	if cfg.ExplicitSwapCalls {
		t.Fatal("native swaps must default to automatic execution")
	}
	if cfg.SolverMode != solverModeExternal {
		t.Fatalf("solverMode = %q, want %q", cfg.SolverMode, solverModeExternal)
	}
	if !cfg.restrictsToAdapters() {
		t.Fatal("external mode with a configured adapter should restrict execution to adapters")
	}
	if cfg.usesDiscounts() {
		t.Fatal("external mode should not use discounts")
	}
	if cfg.Strategy.Name != defaultStrategyName {
		t.Fatalf("strategy.name = %q, want %q", cfg.Strategy.Name, defaultStrategyName)
	}
}

func TestParseConfigNonceRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		name        string
		yaml        string
		wantRetries int
		wantErr     bool
	}{
		{name: "defaults", wantRetries: 3},
		{name: "disabled", yaml: "maxNonceRetries: 0"},
		{name: "custom", yaml: "maxNonceRetries: 1", wantRetries: 1},
		{name: "negative retries", yaml: "maxNonceRetries: -1", wantErr: true},
		{name: "legacy cancellation field rejected", yaml: "maxCancellationRetries: 1", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseCfg(t, minimalConfig+oneAdapter+tc.yaml+"\n")
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected invalid retry config to fail")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.MaxNonceRetries != tc.wantRetries {
				t.Fatalf("max nonce retries = %d, want %d", cfg.MaxNonceRetries, tc.wantRetries)
			}
		})
	}
}

func TestParseConfig_Strategy(t *testing.T) {
	cfg, err := parseCfg(t, minimalConfig+`
strategy:
  name: webhook
  config:
    url: https://strategy.example
`+oneAdapter)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.Strategy.Name != "webhook" {
		t.Fatalf("strategy.name = %q, want webhook", cfg.Strategy.Name)
	}
	var raw struct {
		URL string `yaml:"url"`
	}
	if err := cfg.Strategy.Config.Decode(&raw); err != nil {
		t.Fatalf("decode strategy config: %v", err)
	}
	if raw.URL != "https://strategy.example" {
		t.Fatalf("strategy url = %q", raw.URL)
	}
}

func TestParseConfig_SolverMode(t *testing.T) {
	a := "\n" + oneAdapter
	cases := map[string]struct {
		yaml          string
		wantMode      string
		wantRestrict  bool
		wantDiscounts bool
		wantErr       bool
	}{
		"external + adapters":         {yaml: "solverMode: external" + a, wantMode: solverModeExternal, wantRestrict: true},
		"external, no adapters":       {yaml: "solverMode: external", wantErr: true},
		"internal + adapters":         {yaml: "solverMode: internal" + a, wantMode: solverModeInternal, wantRestrict: true, wantDiscounts: true},
		"internal, no adapters":       {yaml: "solverMode: internal", wantMode: solverModeInternal, wantDiscounts: true},
		"default + adapters":          {yaml: a, wantMode: solverModeExternal, wantRestrict: true},
		"default, no adapters":        {wantErr: true},
		"invalid mode":                {yaml: "solverMode: hybrid", wantErr: true},
		"old whitelist flag rejected": {yaml: "adapterWhitelistEnabled: true" + a, wantErr: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, err := parseCfg(t, minimalConfig+tc.yaml+"\n")
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected the config to be rejected")
				}
				return
			}
			if err != nil {
				t.Fatalf("parseConfig: %v", err)
			}
			if cfg.SolverMode != tc.wantMode {
				t.Fatalf("solverMode = %q, want %q", cfg.SolverMode, tc.wantMode)
			}
			if cfg.restrictsToAdapters() != tc.wantRestrict {
				t.Fatalf("restrictsToAdapters() = %v, want %v", cfg.restrictsToAdapters(), tc.wantRestrict)
			}
			if cfg.usesDiscounts() != tc.wantDiscounts {
				t.Fatalf("usesDiscounts() = %v, want %v", cfg.usesDiscounts(), tc.wantDiscounts)
			}
		})
	}
}

func TestParseConfig_UnknownKeyRejected(t *testing.T) {
	if _, err := parseCfg(t, minimalConfig+"pollIntervalMs: 100\nordreLimit: 5\n"); err == nil {
		t.Fatal("expected a typo'd key to be rejected")
	}
}

func TestParseConfig_Overrides(t *testing.T) {
	cfg, err := parseCfg(t, minimalConfig+`
listenAddr: ":9000"
pollIntervalMs: 1500
quoteTimeoutMs: 700
orderLimit: 5
reactor: "0x0000000000000000000000000000000000000030"
morphoExecutor: "0x0000000000000000000000000000000000000078"
loanBufferBps: 5
`+oneAdapter)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if cfg.ListenAddr != ":9000" ||
		cfg.PollInterval != 1500*time.Millisecond || cfg.QuoteTimeout != 700*time.Millisecond || cfg.OrderLimit != 5 {
		t.Fatalf("overrides not applied: %+v", cfg)
	}
	if cfg.Reactor == [20]byte{} {
		t.Fatalf("reactor not parsed")
	}
	if want := common.HexToAddress("0x78"); cfg.MorphoExecutor != want || cfg.merkleConfig().MorphoExecutor != want {
		t.Fatalf("morphoExecutor not parsed")
	}
	if cfg.LoanBufferBps != 5 {
		t.Fatalf("loanBufferBps = %d, want 5", cfg.LoanBufferBps)
	}
}

func TestParseConfig_Adapters(t *testing.T) {
	cfg, err := parseCfg(t, minimalConfig+oneAdapter)
	if err != nil {
		t.Fatalf("parseConfig: %v", err)
	}
	if len(cfg.Adapters) != 1 {
		t.Fatalf("adapters = %d, want 1", len(cfg.Adapters))
	}
	v := cfg.Adapters[0]
	if v.Adapter != common.HexToAddress("0x0000000000000000000000000000000000000042") {
		t.Fatalf("adapter entry not parsed: %+v", v)
	}
	if v.Vault != (common.Address{}) || v.TokenOut != (common.Address{}) {
		t.Fatalf("vault/asset should be unresolved before startup: %+v", v)
	}
}

func TestParseConfig_BadAdapter(t *testing.T) {
	cases := map[string]string{
		"bad adapter address": `
adapters:
  - "not-an-address"
`,
		"zero adapter address": `
adapters:
  - "0x0000000000000000000000000000000000000000"
`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseCfg(t, minimalConfig+body); err == nil {
				t.Fatalf("expected an error for %q", name)
			}
		})
	}
}

func TestParseConfig_Errors(t *testing.T) {
	cases := map[string]string{ //nolint:gosec // G101 false positive: YAML test fixtures, not credentials.
		"missing backendUrl": `
backendSharedSecretEnv: S
executor: "0x0000000000000000000000000000000000000010"
`,
		"missing sharedSecretEnv": `
backendUrl: https://x
executor: "0x0000000000000000000000000000000000000010"
`,
		"bad executor": `
backendUrl: https://x
backendSharedSecretEnv: S
executor: "not-an-address"
`,
		"bad morphoExecutor":                    minimalConfig + oneAdapter + "morphoExecutor: \"0x\"\n",
		"loanBufferBps without morphoExecutor":  minimalConfig + oneAdapter + "loanBufferBps: 5\n",
		"morphoExecutor without loanBufferBps":  minimalConfig + oneAdapter + "morphoExecutor: \"0x0000000000000000000000000000000000000078\"\n",
		"external mode requires adapters":       minimalConfig + "solverMode: external\n",
		"removed discountsEnabled key rejected": minimalConfig + "discountsEnabled: true\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseCfg(t, body); err == nil {
				t.Fatalf("expected an error for %q", name)
			}
		})
	}
}

func TestQuoteOnlyDoesNotStartExecution(t *testing.T) {
	cfg, err := parseCfg(t, minimalConfig+"solverMode: internal\nquoteOnly: true\n")
	if err != nil || !cfg.QuoteOnly {
		t.Fatalf("quoteOnly config: %+v %v", cfg, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	s := &Solver{cfg: cfg} // No executor: entering the fill path would panic.
	go func() { defer close(done); s.runExecution(ctx) }()
	select {
	case <-done:
		t.Fatal("quote-only execution returned before shutdown")
	case <-time.After(10 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("quote-only shutdown blocked")
	}
}

func TestLocalRecipeExecutorSelectsMode(t *testing.T) {
	const recipe = `recipeExecutors: ["0x0000000000000000000000000000000000000043"]
curator: {url: https://curator.example/api/v1}
`
	for _, tc := range []struct {
		name, text, want string
		merkle           bool
	}{
		{name: "singular adapter is unsupported", text: `adapter: "0x0000000000000000000000000000000000000042"`, want: "field adapter not found"},
		{name: "adapters preserve native mode", text: oneAdapter},
		{name: "recipe selects connector mode", text: recipe, merkle: true},
		{name: "explicit swaps require native mode", text: recipe + "explicitSwapCalls: true\n", want: "explicitSwapCalls"},
		{name: "invalid swap setting", text: oneAdapter + "explicitSwapCalls: auto\n", want: "bool"},
		{name: "obsolete state directory", text: recipe + "stateDir: /persistent/rfq-merkle\n", want: "field stateDir not found"},
		{name: "adapters and recipe executor conflict", text: recipe + oneAdapter, want: "mutually exclusive"},
		{name: "zero executor", text: `recipeExecutors: ["0x0000000000000000000000000000000000000000"]`, want: "recipeExecutor"},
		{name: "bad executor", text: `recipeExecutors: [no]`, want: "recipeExecutor"},
		{name: "no curator", text: `recipeExecutors: ["0x0000000000000000000000000000000000000043"]`, want: "curator"},
		{name: "quote only requires curator", text: `recipeExecutors: ["0x0000000000000000000000000000000000000043"]
quoteOnly: true
`, want: "curator"},
		{name: "quote only rejects invalid curator", text: `recipeExecutors: ["0x0000000000000000000000000000000000000043"]
quoteOnly: true
curator: {url: invalid}
`, want: "curator"},
		{name: "quote only with curator", text: recipe + "quoteOnly: true\n", merkle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseCfg(t, minimalConfig+tc.text)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("want %s, got %v", tc.want, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (len(cfg.RecipeExecutors) > 0) != tc.merkle {
				t.Fatalf("wrong mode: %+v", cfg)
			}
			if tc.merkle && (len(cfg.Adapters) > 0 || !cfg.usesDiscounts()) {
				t.Fatal("recipe mode must use signed connector discounts without adapters")
			}
		})
	}
}
