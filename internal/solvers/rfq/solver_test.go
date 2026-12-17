package rfq

import (
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"

	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/permit/permittest"
)

func TestRunExternalFailsForUnauthorizedConfiguredAdapter(t *testing.T) {
	adapter := common.HexToAddress("0x0000000000000000000000000000000000000042")
	executor := common.HexToAddress("0x0000000000000000000000000000000000000010")
	rdr := &fakeRecoveryReader{authErr: errors.New("adapter is not authorized")}
	var logs []string
	s := &Solver{
		cfg: &Config{
			Executor:   executor,
			SolverMode: solverModeExternal,
			Adapters:   []recoveryVault{{Adapter: adapter}},
		},
		exec: &executionService{reader: rdr, permits: permittest.Ordinary{}},
		log:  funcr.NewJSON(func(entry string) { logs = append(logs, entry) }, funcr.Options{}),
	}

	err := s.Run(observability.WithLogger(t.Context(), s.log))
	if err == nil || !strings.Contains(err.Error(), "rfq: validate direct authorization: adapter is not authorized") {
		t.Fatalf("Run() error = %v, want direct authorization startup failure", err)
	}
	if rdr.authCalls != 1 {
		t.Fatalf("authorization checks = %d, want 1", rdr.authCalls)
	}
	if rdr.setCalls != 1 {
		t.Fatalf("quote metadata assignments = %d, want 1 before server start", rdr.setCalls)
	}
	logged := strings.Join(logs, "\n")
	if !strings.Contains(logged, "external adapter authorization failed") ||
		!strings.Contains(logged, "adapter is not authorized") ||
		!strings.Contains(logged, executor.Hex()) ||
		!strings.Contains(logged, `"error"`) {
		t.Fatalf("authorization failure was not logged with its reason: %s", logged)
	}
}

// TestBuildServices_WhitelistWiring pins the configured scope on both quote and execution services.
func TestBuildServices_WhitelistWiring(t *testing.T) {
	listed := common.HexToAddress("0x0000000000000000000000000000000000000042")
	rogue := common.HexToAddress("0x00000000000000000000000000000000000000aa")
	cfg := &Config{
		BackendURL:  "https://rfq-backend.example",
		Executor:    common.HexToAddress("0x0000000000000000000000000000000000000010"),
		Adapters:    []recoveryVault{{Adapter: listed}},
		TokenPolicy: testPermissionedPolicy(t, permissionedToken),
	}
	st := newStore(func() time.Time { return time.Unix(0, 0) })

	// scopedToConfigured asserts wl is non-nil and admits exactly the configured adapter.
	scopedToConfigured := func(t *testing.T, name string, wl adapterWhitelist) {
		t.Helper()
		if wl == nil {
			t.Fatalf("%s service: whitelist not wired (nil = fail open)", name)
		}
		if !wl.allows(listed) || wl.allows(rogue) {
			t.Fatalf("%s service: whitelist = %v, want exactly the configured adapters", name, wl)
		}
	}

	// External + configured adapters ⇒ both quote and execution scope to the configured adapters.
	cfg.SolverMode = solverModeExternal
	quotes, exec := buildServices(cfg, 1, st, nil, nil, func() bool { return true }, nil, logr.Discard())
	scopedToConfigured(t, "quote", quotes.whitelist)
	scopedToConfigured(t, "execution", exec.whitelist)
	if !quotes.tokenPolicy.RequiresSingleRoute(permissionedToken) ||
		!exec.tokenPolicy.RequiresSingleRoute(permissionedToken) {
		t.Fatal("token policy was not wired to both quote and execution services")
	}

	// Internal + configured adapters ⇒ both paths use the same configured scope.
	cfg.SolverMode = solverModeInternal
	quotes, exec = buildServices(cfg, 1, st, nil, nil, func() bool { return true }, nil, logr.Discard())
	scopedToConfigured(t, "quote", quotes.whitelist)
	scopedToConfigured(t, "execution", exec.whitelist)

	// Internal + no adapters ⇒ neither path scopes (both nil): the filler quotes/fills off discounts only.
	cfg.Adapters = nil
	quotes, exec = buildServices(cfg, 1, st, nil, nil, func() bool { return true }, nil, logr.Discard())
	if quotes.whitelist != nil || exec.whitelist != nil {
		t.Fatal("internal mode with no adapters should wire both whitelists nil (filtering off)")
	}
}

// TestBuildServices_InternalModeQuoteScoping is the end-to-end guard for internal-mode quote scoping: a
// filler built (via buildServices, the real wiring path) from an INTERNAL-mode config with one configured
// adapter must drop a request adapter it isn't scoped to at quote time, while still quoting through its
// own configured adapter. This pins the feature through the config→service wiring rather than a hand-set
// whitelist.
func TestBuildServices_InternalModeQuoteScoping(t *testing.T) {
	clk := func() time.Time { return time.Unix(0, 0) }
	st := newStore(clk)
	cfg := &Config{
		BackendURL: "https://rfq-backend.example",
		Executor:   common.HexToAddress("0x0000000000000000000000000000000000000010"),
		SolverMode: solverModeInternal,
		Adapters:   []recoveryVault{{Adapter: vlt}}, // the only adapter this filler is scoped to
	}

	quotes, _ := buildServices(cfg, 1, st, nil, nil, func() bool { return true }, nil, logr.Discard())
	// buildServices wires real dependencies; swap in test fakes. The default strategy prices the tOut
	// asset-group at 1.000000 USDC.
	quotes.resolveRoute = func(_, _, _ common.Address, _ int) (common.Address, common.Address, bool) {
		return common.Address{}, vlt, true
	}
	quotes.strategy = newDefaultTestStrategy()

	rogue := common.HexToAddress("0x00000000000000000000000000000000000000aa")
	rogueAdapter := validQuoteBody().Adapters[0]
	rogueAdapter.Adapter = rogue.Hex() // Not scoped: must be dropped.

	// (1) Request offering ONLY the non-configured adapter ⇒ declined (nil → HTTP 204).
	onlyRogue := validQuoteBody()
	onlyRogue.QuoteID = "33333333-3333-4333-8333-333333333333"
	onlyRogue.Adapters = []quoteAdapter{rogueAdapter}
	decision, err := quotes.quote(t.Context(), &onlyRogue)
	if err != nil {
		t.Fatalf("quote (only non-configured adapter): unexpected error %v", err)
	}
	if decision.response != nil {
		t.Fatalf("quote (only non-configured adapter): got %+v, want nil (declined: out of adapter scope)", decision.response)
	}
	// (2) Request offering the configured adapter alongside the rogue one ⇒ quoted through the configured
	// adapter only (the rogue leg, despite a better rate, is filtered out before selection).
	mixed := validQuoteBody() // validQuoteBody's single adapter is vlt (the configured one)
	mixed.Adapters = append(mixed.Adapters, rogueAdapter)
	decision, err = quotes.quote(t.Context(), &mixed)
	if err != nil {
		t.Fatalf("quote (configured + rogue): unexpected error %v", err)
	}
	if decision.response == nil {
		t.Fatal("quote (configured + rogue): got nil, want a quote through the configured adapter")
	}
	if decision.response.AmountOut != "1000000" {
		t.Fatalf("amountOut = %s, want quote through the configured adapter", decision.response.AmountOut)
	}
}

func TestBuildServices_InternalFillScopesDiscounts(t *testing.T) {
	now := func() time.Time { return time.Unix(1, 0) }
	cfg := &Config{SolverMode: solverModeInternal, Adapters: []recoveryVault{{Adapter: vlt}}}
	_, exec := buildServices(cfg, 1, newStore(now), nil, nil, nil, nil, logr.Discard())
	exec.now = now
	exec.backend = &fakeBackend{discounts: &discountsResponse{Discounts: []discountListItem{
		{DiscountID: "0x" + strings.Repeat("a", 64), DiscountPrecision: "1000000", Adapter: vlt.Hex(),
			TokenToRedeem: tIn.Hex(), Collateral: tOut.Hex(), Discount: "500", Deadline: 100, MaxAssets: "1000"},
		{DiscountID: "0x" + strings.Repeat("b", 64), DiscountPrecision: "1000000", Adapter: common.HexToAddress("0xaa").Hex(),
			TokenToRedeem: tIn.Hex(), Collateral: tOut.Hex(), Discount: "500", Deadline: 100, MaxAssets: "1000"},
		{DiscountID: "0x" + strings.Repeat("c", 64), DiscountPrecision: "100000000", Adapter: common.HexToAddress("0xbb").Hex(),
			TokenToRedeem: tIn.Hex(), Collateral: tOut.Hex(), Discount: "500", Deadline: 100, MaxAssets: "1000"},
	}}}
	inventory := discountInventoriesFor(t, exec, nil)
	if len(inventory) != 1 || inventory[0].Adapter != vlt {
		t.Fatalf("fill inventory = %+v, want only configured native adapter", inventory)
	}
}
