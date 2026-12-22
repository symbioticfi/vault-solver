package rfq

import (
	"bytes"
	"context"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	gethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/go-errors/errors"
	"github.com/go-logr/logr"
	"github.com/prometheus/client_golang/prometheus"

	morphoexecutor "github.com/symbioticfi/vault-solver/api/bindings/morpho/executor"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/execution"
	liquidstrategies "github.com/symbioticfi/vault-solver/internal/liquidlane/strategies"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/observability/metricstest"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/strategies/types"
	"github.com/symbioticfi/vault-solver/internal/txmanager"
)

type fakeBackend struct {
	open         []backendOrder
	executable   *backendOrder
	order        *backendOrder
	discount     *resolveDiscountResponse
	discounts    *discountsResponse
	discountsErr error
	resolveCalls int
	listCalls    int
	orderListErr error
	orderErr     error
}

func (f *fakeBackend) listOpenOrders(context.Context, string, int) ([]backendOrder, error) {
	return f.open, f.orderListErr
}
func (f *fakeBackend) getExecutableOrder(context.Context, string, string) (*backendOrder, error) {
	return f.executable, nil
}
func (f *fakeBackend) getOrder(context.Context, string) (*backendOrder, error) {
	return f.order, f.orderErr
}

func (f *fakeBackend) resolveDiscount(context.Context, string) (*resolveDiscountResponse, error) {
	f.resolveCalls++
	return f.discount, nil
}

func (f *fakeBackend) listDiscounts(context.Context) (*discountsResponse, error) {
	f.listCalls++
	if f.discountsErr != nil {
		return nil, f.discountsErr
	}
	if f.discounts == nil {
		return &discountsResponse{}, nil
	}
	return f.discounts, nil
}

// fakeRecoveryReader is the solver-owned on-chain surface used to assemble fill-time inputs.
// readPermissionedVaultInventories is only invoked when vaults are configured.
type fakeRecoveryReader struct {
	permInv    []solverInventory
	permErr    error
	authErr    error
	authCalls  int
	setCalls   int
	quoteOut   map[common.Address]*big.Int
	chainBlock uint64
	chainTime  time.Time
	chainErr   error
}

func (f *fakeRecoveryReader) latestBlock(context.Context) (uint64, time.Time, error) {
	return f.chainBlock, f.chainTime, f.chainErr
}

func (f *fakeRecoveryReader) readQuoteCandidates(
	ctx context.Context,
	inventory []solverInventory,
	tokenIn common.Address,
	tokenOut common.Address,
	amountIn *big.Int,
	pending pendingReservations,
	trace liquidstrategies.DecisionTrace,
) ([]liquidlane.QuoteCandidate, error) {
	return (&fakeQuoteCandidateReader{out: f.quoteOut}).readQuoteCandidates(
		ctx, inventory, tokenIn, tokenOut, amountIn, pending, trace,
	)
}

func (f *fakeRecoveryReader) readPermissionedVaultInventories(
	context.Context, common.Address, common.Address, []recoveryVault, liquidstrategies.DecisionTrace,
) ([]solverInventory, int, error) {
	return f.permInv, len(f.permInv), f.permErr
}

func (f *fakeRecoveryReader) resolveVaults(_ context.Context, vaults []recoveryVault) ([]recoveryVault, error) {
	return vaults, nil
}

func (f *fakeRecoveryReader) setQuoteAdapters([]recoveryVault)                          { f.setCalls++ }
func (f *fakeRecoveryReader) warmQuoteAdapters(context.Context, []common.Address) error { return nil }

func (f *fakeRecoveryReader) validateDirectAuthorization(
	context.Context, common.Address, []recoveryVault,
) error {
	f.authCalls++
	return f.authErr
}

type fakeTxm struct {
	calls    int
	lastReq  txmanager.Request
	result   txmanager.Result
	onResult func()
}

func (f *fakeTxm) Send(ctx context.Context, req txmanager.Request) txmanager.Result {
	f.calls++
	f.lastReq = req
	if req.ObserveReceipt != nil && f.result.Receipt != nil {
		req.ObserveReceipt(ctx, f.result)
	}
	if f.onResult != nil {
		f.onResult()
	}
	return f.result
}

func confirmedTxResult() txmanager.Result {
	return txmanager.Result{
		Hash:    common.HexToHash("0xdead"),
		Outcome: txmanager.OutcomeConfirmed,
		Receipt: &gethtypes.Receipt{Status: gethtypes.ReceiptStatusSuccessful},
	}
}

func strPtr(s string) *string { return &s }
func i64Ptr(i int64) *int64   { return &i }

// newExec builds an internal-solver service (discountsEnabled: true); the external path is covered by
// the TestExecution_DiscountsDisabled* tests, which flip the field.
func newExec(t *testing.T, st *store, be orderBackend, txm txSender) *executionService {
	t.Helper()
	return &executionService{
		chainID: 1, executor: common.HexToAddress("0x0000000000000000000000000000000000000010"),
		orderLimit: 20, backend: be, store: st, txm: txm, discountsEnabled: true,
		maxNonceRetries: defaultMaxNonceRetries, pollInterval: defaultPollInterval,
		strategy: fixedFillStrategy{plan: baseFillPlan()}, strategyName: defaultStrategyName,
		// One configured vault whose fill-time inventory backs baseFillPlan's leg, so the plan's
		// output is attributable to a candidate and can be reserved.
		vaults: []recoveryVault{{Adapter: vlt}},
		reader: &fakeRecoveryReader{
			chainTime: time.Unix(0, 0),
			permInv:   []solverInventory{testInventory(vlt, tIn, tOut, maxUint256(), maxUint256())},
			quoteOut:  map[common.Address]*big.Int{tOut: big.NewInt(900000)},
		},
		links: observability.NewSpanLinks(),
		log:   logr.Discard(), now: func() time.Time { return time.Unix(0, 0) },
		inflight: make(map[string]bool), submitWake: make(chan struct{}, 1),
	}
}

type fixedFillStrategy struct {
	plan    *types.FillPlan
	err     error
	onBuild func()
}

func (s fixedFillStrategy) DecideQuote(
	context.Context,
	types.QuoteInput,
) (types.QuoteOutput, error) {
	return types.QuoteOutput{}, nil
}

func (s fixedFillStrategy) BuildFillPlan(
	context.Context,
	types.FillInput,
) (*types.FillPlan, error) {
	if s.onBuild != nil {
		s.onBuild()
	}
	return s.plan, s.err
}

func baseFillPlan() *types.FillPlan {
	return &types.FillPlan{
		QuoteID: "q1", TokenIn: tIn, TokenOut: tOut,
		AmountIn: big.NewInt(1_000000000000000000), QuotedAmountOut: big.NewInt(900000),
		Legs: []types.FillLeg{{
			Adapter: vlt, AmountIn: big.NewInt(1_000000000000000000), AmountOut: big.NewInt(900000),
		}},
	}
}

func discountFillPlan(h common.Hash) *types.FillPlan {
	return &types.FillPlan{
		QuoteID: "q1", TokenIn: tIn, TokenOut: tOut,
		AmountIn: big.NewInt(1_000000000000000000), QuotedAmountOut: big.NewInt(900000),
		Legs: []types.FillLeg{{
			Adapter: vlt, AmountIn: big.NewInt(1_000000000000000000), AmountOut: big.NewInt(900000),
			MaxRate: big.NewInt(1), DiscountID: &h,
		}},
	}
}

// offerDiscountCandidate makes discount id a live fill-time candidate through vlt, the only source of
// liquidity, so a discount leg is attributable and can be reserved.
func offerDiscountCandidate(e *executionService, be *fakeBackend, id common.Hash) {
	e.vaults = nil
	be.discounts = &discountsResponse{Discounts: []discountListItem{{DiscountPrecision: "1000000",
		DiscountID: id.Hex(), Adapter: vlt.Hex(), TokenToRedeem: tIn.Hex(),
		Collateral: tOut.Hex(), CollateralDecimals: 6,
		Discount: "500", Deadline: 4_102_444_800,
		MaxAssets: "10000000",
	}}}
}

// backend order whose payload matches sampleOrder() from order_test.go.
func fillFixtures(t *testing.T) (*store, *fakeBackend) {
	t.Helper()
	st := newStore(func() time.Time { return time.Unix(0, 0) })
	encoded, err := orderTupleArgs.Pack(sampleOrder())
	if err != nil {
		t.Fatalf("pack order: %v", err)
	}
	filler := "0x0000000000000000000000000000000000000010"
	executable := &backendOrder{
		OrderID: "o1", OrderStatus: "open", QuoteID: "q1",
		Outputs:      []backendOut{{Token: tOut.Hex(), Amount: "900000", Recipient: "0x0000000000000000000000000000000000000099"}},
		EncodedOrder: strPtr(hexutil.Encode(encoded)), ProtocolSignature: strPtr("0xabcd"), Deadline: i64Ptr(4_102_444_800), Filler: &filler,
	}
	be := &fakeBackend{
		open:       []backendOrder{{OrderID: "o1", OrderStatus: "open", QuoteID: "q1", Filler: &filler}},
		executable: executable,
		order:      &backendOrder{OrderID: "o1", OrderStatus: "filled", QuoteID: "q1"},
	}
	return st, be
}

func TestExecution_RejectsWrongOrderID(t *testing.T) {
	st, be := fillFixtures(t)
	be.executable.OrderID = "o2"
	txm := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, txm)
	syncCycle(t.Context(), e)
	if txm.calls != 0 {
		t.Fatal("submitted a different order than the requested award")
	}
}

func TestExecution_DirectFillHappyPath(t *testing.T) {
	st, be := fillFixtures(t)
	txm := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, txm)

	syncCycle(context.Background(), e)

	rec := st.order("o1")
	if rec == nil || rec.Status != statusFilled {
		t.Fatalf("status = %v, want filled", rec)
	}
	if len(txm.lastReq.Data) < 4 {
		t.Fatalf("no fill calldata sent")
	}
	if want := time.Unix(4_102_444_800, 0); !txm.lastReq.Deadline.Equal(want) {
		t.Fatalf("fill Deadline = %v, want order deadline %v", txm.lastReq.Deadline, want)
	}
}

func TestExecution_LoanFillsThroughMorphoExecutor(t *testing.T) {
	order, leg, morphoExecutor := sampleOrder(), baseFillPlan().Legs[0], common.HexToAddress("0x78")
	order.Request.Outputs[0].Amount = big.NewInt(800000)
	order.Outputs[0].Amount = big.NewInt(890000)
	encoded, err := orderTupleArgs.Pack(order)
	if err != nil {
		t.Fatal(err)
	}
	funding, err := execution.Transfer(tIn, leg.Adapter, leg.AmountIn)
	if err != nil {
		t.Fatal(err)
	}
	swap, err := execution.Swap(leg.Adapter, morphoExecutor, tIn, leg.AmountIn, leg.AmountOut)
	if err != nil {
		t.Fatal(err)
	}
	want := morphoexecutor.NewLiquidLaneMorphoExecutor().PackExecute(morphoexecutor.IMorphoReactorOrder{
		Borrower: order.Swapper, Filler: morphoExecutor, MarketId: [32]byte{0x77}, AmountIn: order.Request.AmountIn,
		AmountOut: big.NewInt(800000), Close: true, Nonce: big.NewInt(2), Deadline: order.Request.Deadline,
	}, order.SwapperSignature, morphoexecutor.Signature{V: 27},
		[]morphoexecutor.IExecutorCall{morphoexecutor.IExecutorCall(funding), morphoexecutor.IExecutorCall(swap)})
	st, be := fillFixtures(t)
	be.executable.EncodedOrder, be.executable.Outputs[0].Amount = strPtr(hexutil.Encode(encoded)), "890000"
	// The order and the authorization are words 0-7 and 9-11 of the execute arguments.
	be.executable.MorphoOrder = strPtr(hexutil.Encode(slices.Concat(want[4:260], want[292:388])))
	txm := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, txm)
	e.morphoExecutor = morphoExecutor

	syncCycle(t.Context(), e)

	if txm.lastReq.To != morphoExecutor || !bytes.Equal(txm.lastReq.Data, want) {
		t.Fatalf("sent %x to %s, want %x", txm.lastReq.Data, txm.lastReq.To.Hex(), want)
	}
}

func TestExecution_ExplicitSwapCalls(t *testing.T) {
	cfg, err := parseCfg(t, minimalConfig+oneAdapter+"explicitSwapCalls: true\n")
	if err != nil {
		t.Fatal(err)
	}
	_, e := buildServices(cfg, 1, newStore(time.Now), nil, nil, nil, nil, logr.Discard())
	exec := &executable{signature: []byte{0xab, 0xcd}}
	data, _, ok := e.buildFillCalldata(t.Context(), "o1", exec, sampleOrder(), baseFillPlan(), time.Now())
	want, err := encodeFill(sampleOrder(), exec.signature, directSwaps(baseFillPlan(), tIn, cfg.Executor), nil, true)
	if !ok || err != nil || !bytes.Equal(data, want) {
		t.Fatalf("fill did not use explicit swap calls: %v", err)
	}
}

func TestExecution_SubmissionDeadlineAccountsForPlanningLatency(t *testing.T) {
	st, be := fillFixtures(t)
	txm := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, txm)
	wallNow := time.Unix(1_000, 0)
	e.now = func() time.Time { return wallNow }
	e.reader.(*fakeRecoveryReader).chainTime = time.Unix(1_010, 0)
	e.strategy = fixedFillStrategy{
		plan: baseFillPlan(),
		onBuild: func() {
			wallNow = wallNow.Add(15 * time.Second)
		},
	}

	syncCycle(t.Context(), e)

	want := time.Unix(4_102_444_790, 0)
	if !txm.lastReq.Deadline.Equal(want) {
		t.Fatalf("fill Deadline = %v, want skew-preserving %v", txm.lastReq.Deadline, want)
	}
}

func TestExecution_DoesNotAdmitFillWhoseDeadlineElapsedDuringPlanning(t *testing.T) {
	st, be := fillFixtures(t)
	txm := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, txm)
	wallNow := time.Unix(1_000, 0)
	e.now = func() time.Time { return wallNow }
	e.reader.(*fakeRecoveryReader).chainTime = time.Unix(4_102_444_790, 0)
	e.strategy = fixedFillStrategy{
		plan: baseFillPlan(),
		onBuild: func() {
			wallNow = wallNow.Add(10 * time.Second)
		},
	}

	syncCycle(t.Context(), e)

	if txm.lastReq.Data != nil {
		t.Fatal("fill was admitted after its chain deadline elapsed")
	}
	rec := st.order("o1")
	if rec == nil || rec.Status != statusFailed ||
		!strings.Contains(rec.LastError, "deadline elapsed before submission: order deadline 2100-01-01T00:00:00Z") ||
		!strings.Contains(rec.LastError, "planning took 10s") {
		t.Fatalf("status = %+v, want deadline failure naming the order deadline and planning time", rec)
	}
}

// A fill left without candidates fails with what it read and why each item was dropped.
func TestExecution_EmptyFillNamesInventoryRead(t *testing.T) {
	rogue := common.HexToAddress("0x00000000000000000000000000000000000000aa")
	offer := func(adapter, tokenToRedeem common.Address) discountListItem {
		return discountListItem{DiscountPrecision: "1000000", DiscountID: "0x" + strings.Repeat("a", 64),
			Adapter: adapter.Hex(), TokenToRedeem: tokenToRedeem.Hex(), Collateral: tOut.Hex(),
			CollateralDecimals: 6, Discount: "500", Deadline: 4_102_444_800, MaxAssets: "10000000"}
	}
	for name, tc := range map[string]struct {
		discounts    []discountListItem
		discountsErr error
		want         string
	}{
		"dropped offers": {
			discounts: []discountListItem{offer(rogue, tIn), offer(vlt, tOut)},
			want: "no fill candidates (1 configured vaults, 0 of 0 direct inventories authorized, " +
				"0 discount inventories, 0 candidates from 0 inventories, dropped: " +
				"discount adapter is not whitelisted x1, discount tokenToRedeem is not the order tokenIn x1; last: ",
		},
		"list failure": {
			discountsErr: errors.New("backend down"),
			want:         "0 discount inventories (list discounts failed: backend down), 0 candidates from 0 inventories, dropped: none",
		},
	} {
		t.Run(name, func(t *testing.T) {
			st, be := fillFixtures(t)
			be.discounts = &discountsResponse{Discounts: tc.discounts}
			be.discountsErr = tc.discountsErr
			e := newExec(t, st, be, &fakeTxm{result: confirmedTxResult()})
			e.whitelist = buildAdapterWhitelist(true, e.vaults)
			e.reader.(*fakeRecoveryReader).permInv = nil
			e.strategy = newDefaultTestStrategy()

			syncCycle(t.Context(), e)

			if rec := st.order("o1"); rec == nil || rec.Status != statusFailed || !strings.Contains(rec.LastError, tc.want) {
				t.Fatalf("order = %+v, want failure containing %q", rec, tc.want)
			}
		})
	}
}

func TestRFQFillDeadline(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		discount time.Time
		want     int64
	}{
		{name: "order only", want: 200},
		{name: "order earlier", discount: time.Unix(300, 0), want: 200},
		{name: "selected discount earlier", discount: time.Unix(100, 0), want: 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := rfqFillDeadline(time.Unix(200, 0), tt.discount); got.Unix() != tt.want {
				t.Fatalf("deadline = %d, want %d", got.Unix(), tt.want)
			}
		})
	}
}

func TestExecution_RejectsBackendOutputMismatch(t *testing.T) {
	st, be := fillFixtures(t)
	be.executable.Outputs[0].Amount = "899999"
	txm := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, txm)

	syncCycle(context.Background(), e)

	if rec := st.order("o1"); rec == nil || rec.Status != statusFailed {
		t.Fatalf("status = %v, want failed", rec)
	}
	if len(txm.lastReq.Data) != 0 {
		t.Fatal("fill transaction was sent for inconsistent backend metadata")
	}
}

func TestExecution_RevertReconcilesFilled(t *testing.T) {
	st, be := fillFixtures(t)
	txm := &fakeTxm{result: txmanager.Result{
		Hash:    common.HexToHash("0xdead"),
		Outcome: txmanager.OutcomeReverted,
		Err:     errors.New("tx reverted on-chain"),
	}}
	e := newExec(t, st, be, txm)

	syncCycle(context.Background(), e)

	if rec := st.order("o1"); rec == nil || rec.Status != statusFilled {
		t.Fatalf("status = %v, want filled", rec)
	}
}

func TestExecution_FailedFillOutcomesAreMetered(t *testing.T) {
	tests := []struct {
		name    string
		result  txmanager.Result
		outcome string
	}{
		{
			name: "submission error",
			result: txmanager.Result{
				Outcome: txmanager.OutcomeSubmissionError,
				Err:     errors.New("signing failed"),
			},
			outcome: liquidlane.FillOutcomeFailure,
		},
		{
			name: "not admitted",
			result: txmanager.Result{
				Outcome:     txmanager.OutcomeSubmissionError,
				Err:         errors.New("admission rejected"),
				NotAdmitted: true,
			},
			outcome: liquidlane.FillOutcomeNotAdmitted,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			st, be := fillFixtures(t)
			reg := prometheus.NewRegistry()
			metrics, err := newRFQMetrics(reg, st, "")
			if err != nil {
				t.Fatal(err)
			}
			e := newExec(t, st, be, &fakeTxm{result: test.result})
			e.metrics = metrics

			syncCycle(t.Context(), e)

			if rec := st.order("o1"); rec == nil || rec.Status != statusFailed {
				t.Fatalf("status = %v, want failed", rec)
			}
			for _, outcome := range []string{liquidlane.FillOutcomeFailure, liquidlane.FillOutcomeNotAdmitted} {
				want := float64(0)
				if outcome == test.outcome {
					want = 1
				}
				metricstest.RequireWorkflowEventCount(t, reg, Name, "fill", outcome, want)
			}
		})
	}
}

func TestExecution_IncludedUnconfirmedStaysSubmitted(t *testing.T) {
	st, be := fillFixtures(t)
	be.order.OrderStatus = "open"
	txm := &fakeTxm{result: txmanager.Result{
		Hash:    common.HexToHash("0xdead"),
		Outcome: txmanager.OutcomeIncludedUnconfirmed,
		Err:     errors.New("confirmation wait failed"),
	}}
	e := newExec(t, st, be, txm)

	syncCycle(context.Background(), e)

	if rec := st.order("o1"); rec == nil || rec.Status != statusSubmitted {
		t.Fatalf("status = %v, want submitted", rec)
	}
}

func TestExecution_DiscountFill(t *testing.T) {
	st, be := fillFixtures(t)
	h := common.HexToHash("0x00000000000000000000000000000000000000000000000000000000000000ab")
	be.discount = &resolveDiscountResponse{DiscountPrecision: "1000000",
		DiscountID: h.Hex(),
		Discount: discountTerms{
			Adapter: vlt.Hex(), TokenToRedeem: tIn.Hex(), Discount: "500",
			Signer:   "0x00000000000000000000000000000000000000a1",
			Protocol: "0x00000000000000000000000000000000000000a2",
			Nonce:    "1", Deadline: 4_102_444_700,
		},
		SignerSignature: "0xaa", ProtocolDeadline: 4_102_444_750, ProtocolSignature: "0xbb",
	}
	txm := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, txm)
	offerDiscountCandidate(e, be, h)
	e.strategy = fixedFillStrategy{plan: discountFillPlan(h)}

	syncCycle(context.Background(), e)

	if rec := st.order("o1"); rec == nil || rec.Status != statusFilled {
		t.Fatalf("status = %v, want filled", rec)
	}
	if be.resolveCalls != 1 {
		t.Fatalf("resolveDiscount calls = %d, want 1", be.resolveCalls)
	}
	if len(txm.lastReq.Data) < 4 {
		t.Fatalf("no fill calldata sent")
	}
	if want := time.Unix(4_102_444_700, 0); !txm.lastReq.Deadline.Equal(want) {
		t.Fatalf("fill Deadline = %v, want signer deadline %v", txm.lastReq.Deadline, want)
	}
}

// TestExecution_DiscountOnlyRecovery_EmptyVaults proves a discount-only solver (no configured vaults)
// still rebuilds a fill plan after a restart: BuildFillPlan skips the direct (vault) read but consults
// the backend's live discounts, rebuilds a discount-leg plan, and fills. (Regression: the old
// `len(vaults)==0` guard returned before the discount path ran.)
func TestExecution_DiscountOnlyRecovery_EmptyVaults(t *testing.T) {
	_, be := fillFixtures(t)
	st := newStore(func() time.Time { return time.Unix(0, 0) })

	h := common.HexToHash("0x00000000000000000000000000000000000000000000000000000000000000ab")
	// Backend offers a live discount redeemable against tIn with collateral == tOut (the order's output).
	be.discounts = &discountsResponse{Discounts: []discountListItem{{DiscountPrecision: "1000000",
		DiscountID: h.Hex(), Adapter: vlt.Hex(), TokenToRedeem: tIn.Hex(),
		Collateral: tOut.Hex(), CollateralDecimals: 6,
		Discount: "500", Deadline: 4_102_444_800,
		MaxAssets: "10000000", // 1e7 liquidity, rate 1.0 → 1000000 out ≥ 900000 required
	}}}
	be.discount = &resolveDiscountResponse{DiscountPrecision: "1000000",
		DiscountID: h.Hex(),
		Discount: discountTerms{
			Adapter: vlt.Hex(), TokenToRedeem: tIn.Hex(), Discount: "500",
			Signer:   "0x00000000000000000000000000000000000000a1",
			Protocol: "0x00000000000000000000000000000000000000a2",
			Nonce:    "1", Deadline: 4_102_444_750,
		},
		SignerSignature: "0xaa", ProtocolDeadline: 4_102_444_700, ProtocolSignature: "0xbb",
	}
	txm := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, txm)
	// No vaults configured (discount-only solver); fill-plan recovery prices via the default
	// strategy's own dependency.
	e.vaults = nil
	// The adapter's own quote prices the discount leg: floor(1000000 * (1e6 - 500) / 1e6) = 999500.
	e.reader = &fakeRecoveryReader{quoteOut: map[common.Address]*big.Int{tOut: big.NewInt(1_000_000)}}
	e.strategy = newDefaultTestStrategy()

	syncCycle(context.Background(), e)

	if rec := st.order("o1"); rec == nil || rec.Status != statusFilled {
		t.Fatalf("status = %v, want filled (discount-only recovery with empty vaults)", rec)
	}
	if be.resolveCalls != 1 {
		t.Fatalf("resolveDiscount calls = %d, want 1", be.resolveCalls)
	}
	if len(txm.lastReq.Data) < 4 {
		t.Fatalf("no fill calldata sent")
	}
	if want := time.Unix(4_102_444_700, 0); !txm.lastReq.Deadline.Equal(want) {
		t.Fatalf("fill Deadline = %v, want protocol deadline %v", txm.lastReq.Deadline, want)
	}
}

// The backend's advertised rate would cover the order, but the adapter's own quote at the order
// amount pays less, so no fill is planned: the on-chain payout could not meet the order's output.
func TestExecution_DiscountLegPricedFromAdapterQuote(t *testing.T) {
	_, be := fillFixtures(t)
	st := newStore(func() time.Time { return time.Unix(0, 0) })
	h := common.HexToHash("0x00000000000000000000000000000000000000000000000000000000000000ab")
	be.discounts = &discountsResponse{Discounts: []discountListItem{{DiscountPrecision: "1000000",
		DiscountID: h.Hex(), Adapter: vlt.Hex(), TokenToRedeem: tIn.Hex(),
		Collateral: tOut.Hex(), CollateralDecimals: 6,
		Discount: "500", Deadline: 4_102_444_800,
		MaxAssets: "10000000", // advertises 1000000 out; 900000 is required
	}}}
	txm := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, txm)
	e.vaults = nil
	e.reader = &fakeRecoveryReader{quoteOut: map[common.Address]*big.Int{tOut: big.NewInt(500_000)}}
	e.strategy = newDefaultTestStrategy()

	syncCycle(context.Background(), e)

	rec := st.order("o1")
	if rec == nil || rec.Status == statusFilled || !strings.Contains(rec.LastError, "below required amount out") {
		t.Fatalf("status = %v, want no fill priced above the adapter's 499750 payout", rec)
	}
	if be.resolveCalls != 0 || txm.lastReq.Data != nil {
		t.Fatalf("resolve calls = %d, calldata = %x; want no resolution or fill", be.resolveCalls, txm.lastReq.Data)
	}
}

func TestExecution_DiscountAdapterMismatchFails(t *testing.T) {
	st, be := fillFixtures(t)
	// Strategy quotes a discount leg through vlt, but the backend resolves the discount to a
	// different adapter — the fill must be aborted without a tx.
	h := common.HexToHash("0x00000000000000000000000000000000000000000000000000000000000000ab")
	be.discount = &resolveDiscountResponse{DiscountPrecision: "1000000",
		DiscountID: h.Hex(),
		Discount: discountTerms{
			Adapter:       "0x00000000000000000000000000000000000000aa", // not the quoted leg's adapter
			TokenToRedeem: tIn.Hex(), Discount: "500",
			Signer:   "0x00000000000000000000000000000000000000a1",
			Protocol: "0x00000000000000000000000000000000000000a2",
			Nonce:    "1", Deadline: 4_102_444_800,
		},
		SignerSignature: "0xaa", ProtocolDeadline: 4_102_444_800, ProtocolSignature: "0xbb",
	}
	txm := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, txm)
	offerDiscountCandidate(e, be, h)
	e.strategy = fixedFillStrategy{plan: discountFillPlan(h)}

	syncCycle(context.Background(), e)

	rec := st.order("o1")
	if rec == nil || rec.Status != statusFailed {
		t.Fatalf("status = %v, want failed", rec)
	}
	if !strings.Contains(rec.LastError, errDiscountAdapterMismatch.Error()) {
		t.Fatalf("lastError = %q, want adapter-mismatch reason", rec.LastError)
	}
	if txm.lastReq.Data != nil {
		t.Fatalf("should not have sent a fill for a mismatched discount adapter")
	}

	// The order is still open, so the next poll re-arms it and re-evaluates the discount (it could
	// resolve correctly by then — mirrors the TS filler); a persisting mismatch re-fails with no tx.
	syncCycle(context.Background(), e)
	if be.resolveCalls != 2 {
		t.Fatalf("resolveDiscount calls after second cycle = %d, want 2 (re-evaluated)", be.resolveCalls)
	}
	if rec = st.order("o1"); rec == nil || rec.Status != statusFailed {
		t.Fatalf("second cycle status = %v, want failed again", rec)
	}
	if txm.lastReq.Data != nil {
		t.Fatalf("second cycle must not send a fill either")
	}
}

func TestExecution_DiscountInventoriesWhitelist(t *testing.T) {
	listedID := "0x00000000000000000000000000000000000000000000000000000000000000a1"
	rogueID := "0x00000000000000000000000000000000000000000000000000000000000000a2"
	rogue := common.HexToAddress("0x00000000000000000000000000000000000000aa")
	be := &fakeBackend{discounts: &discountsResponse{Discounts: []discountListItem{
		{DiscountPrecision: "1000000", DiscountID: listedID, Adapter: vlt.Hex(), TokenToRedeem: tIn.Hex(), Collateral: tOut.Hex(),
			CollateralDecimals: 6, Discount: "500", Deadline: 4_102_444_800,
			MaxAssets: "10000000"},
		{DiscountPrecision: "1000000", DiscountID: rogueID, Adapter: rogue.Hex(), TokenToRedeem: tIn.Hex(), Collateral: tOut.Hex(),
			CollateralDecimals: 6, Discount: "500", Deadline: 4_102_444_800,
			MaxAssets: "10000000"},
	}}}
	st := newStore(func() time.Time { return time.Unix(0, 0) })

	e := newExec(t, st, be, &fakeTxm{})
	e.whitelist = buildAdapterWhitelist(true, []recoveryVault{{Adapter: vlt}})
	trace, lastDecline := liquidstrategies.DecisionTrace(nil).RecordDeclines()
	out := discountInventoriesFor(t, e, trace)
	if len(out) != 1 || out[0].Adapter != vlt {
		t.Fatalf("whitelisted discountInventories = %+v, want only the listed adapter", out)
	}
	if got := lastDecline(); !strings.Contains(got, "reason=discount adapter is not whitelisted") ||
		!strings.Contains(got, "adapter="+rogue.Hex()) {
		t.Fatalf("rogue adapter decline = %q", got)
	}

	// Disabled via config (nil whitelist): both discounts survive.
	e.whitelist = buildAdapterWhitelist(false, []recoveryVault{{Adapter: vlt}})
	out = discountInventoriesFor(t, e, nil)
	if len(out) != 2 {
		t.Fatalf("unfiltered discountInventories = %d entries, want 2", len(out))
	}
	if out[0].CapacityID == out[1].CapacityID {
		t.Fatalf("unknown discount vaults share capacity id %q", out[0].CapacityID)
	}
}

func discountInventoriesFor(t *testing.T, e *executionService, trace liquidstrategies.DecisionTrace) []solverInventory {
	t.Helper()
	out, err := e.discountInventories(t.Context(), tIn, nil, trace)
	if err != nil {
		t.Fatalf("discount inventories: %v", err)
	}
	return out
}

func TestExecution_DiscountInventoriesSkipsExpired(t *testing.T) {
	be := &fakeBackend{discounts: &discountsResponse{Discounts: []discountListItem{{DiscountPrecision: "1000000",
		DiscountID: "0x00000000000000000000000000000000000000000000000000000000000000a1",
		Adapter:    vlt.Hex(), TokenToRedeem: tIn.Hex(), Collateral: tOut.Hex(),
		CollateralDecimals: 6, Discount: "500", Deadline: 1,
		MaxAssets: "10000000",
	}}}}
	st := newStore(func() time.Time { return time.Unix(2, 0) })
	e := newExec(t, st, be, &fakeTxm{})
	e.now = func() time.Time { return time.Unix(2, 0) }
	e.whitelist = buildAdapterWhitelist(true, []recoveryVault{{Adapter: vlt}})
	trace, lastDecline := liquidstrategies.DecisionTrace(nil).RecordDeclines()
	if out := discountInventoriesFor(t, e, trace); len(out) != 0 {
		t.Fatalf("expired discount inventories = %+v", out)
	}
	if reason := lastDecline(); !strings.Contains(reason, "expired") ||
		!strings.Contains(reason, "deadline=1") || !strings.Contains(reason, "now=2") {
		t.Fatalf("expired discount decline = %q", reason)
	}
}

func TestExecution_DiscountInventoriesExcludeConnectors(t *testing.T) {
	for _, discount := range []string{"0", "500", "1000000"} {
		t.Run(discount, func(t *testing.T) {
			nativeID := "0x00000000000000000000000000000000000000000000000000000000000000a1"
			connector := common.HexToAddress("0x00000000000000000000000000000000000000aa")
			be := &fakeBackend{discounts: &discountsResponse{Discounts: []discountListItem{
				{
					DiscountID:        "0x00000000000000000000000000000000000000000000000000000000000000a2",
					DiscountPrecision: "100000000", Adapter: connector.Hex(), TokenToRedeem: tIn.Hex(),
					Collateral: tOut.Hex(), CollateralDecimals: 6, Discount: discount,
					Deadline: 4_102_444_800, MaxAssets: "10000000",
				},
				{
					DiscountID: nativeID, DiscountPrecision: "1000000", Adapter: vlt.Hex(),
					TokenToRedeem: tIn.Hex(), Collateral: tOut.Hex(), CollateralDecimals: 6,
					Discount: "500", Deadline: 4_102_444_800, MaxAssets: "10000000",
				},
			}}}
			e := newExec(t, newStore(func() time.Time { return time.Unix(0, 0) }), be, &fakeTxm{})
			// A discount-only filler can discover native adapters, but must not treat a
			// connector as one merely because its discount fits the native numeric range.
			e.whitelist = nil
			inventory := discountInventoriesFor(t, e, nil)
			if len(inventory) != 1 || inventory[0].Adapter != vlt || inventory[0].DiscountID == nil ||
				inventory[0].DiscountID.Hex() != nativeID {
				t.Fatalf("native recovery inventory = %+v, want only native discount %s", inventory, nativeID)
			}
		})
	}
}

func TestExecution_MissingFillPlanFails(t *testing.T) {
	_, be := fillFixtures(t)
	st := newStore(func() time.Time { return time.Unix(0, 0) })
	txm := &fakeTxm{result: txmanager.Result{}}
	e := newExec(t, st, be, txm)
	e.strategy = fixedFillStrategy{}

	syncCycle(context.Background(), e)

	if rec := st.order("o1"); rec == nil || rec.Status != statusFailed {
		t.Fatalf("status = %v, want failed (missing fill plan)", rec)
	}
	if txm.lastReq.Data != nil {
		t.Fatalf("should not have sent a tx without a fill plan")
	}
}

func TestExecutionRecoveryMarksPermissionedScopeAsSingleRoute(t *testing.T) {
	strategy := &inputRecordingStrategy{fillPlan: baseFillPlan()}
	e := newExec(t, newStore(func() time.Time { return time.Unix(0, 0) }), &fakeBackend{}, &fakeTxm{})
	e.discountsEnabled = false
	e.tokenPolicy = testPermissionedPolicy(t, tIn)
	e.strategy = strategy
	st := e.store
	st.upsertQueued(queuedOrder{OrderID: "o1", QuoteID: "q1"})

	plan, err := e.buildFillPlan(
		t.Context(), "o1", &executable{quoteID: "q1"}, sampleOrder(), tOut, big.NewInt(900000), 0,
	)
	if err != nil {
		t.Fatalf("buildFillPlan: %v", err)
	}
	if plan == nil {
		t.Fatal("buildFillPlan returned nil")
	}
	if !strategy.fillInput.RequireSingleRoute {
		t.Fatal("permissioned fill recovery input did not require a single route")
	}
}

func TestExecutionRejectsPermissionedScopeMultiLegFillPlan(t *testing.T) {
	plan := baseFillPlan()
	plan.Legs = []types.FillLeg{
		{
			Adapter: vlt, AmountIn: big.NewInt(500000000000000000), AmountOut: big.NewInt(450000),
		},
		{
			Adapter:  common.HexToAddress("0x0000000000000000000000000000000000000004"),
			AmountIn: big.NewInt(500000000000000000), AmountOut: big.NewInt(450000),
		},
	}
	e := newExec(t, newStore(func() time.Time { return time.Unix(0, 0) }), &fakeBackend{}, &fakeTxm{})
	e.discountsEnabled = false
	e.tokenPolicy = testPermissionedPolicy(t, tIn)
	e.strategy = fixedFillStrategy{plan: plan}

	got, err := e.buildFillPlan(
		t.Context(), "o1", &executable{quoteID: "q1"}, sampleOrder(), tOut, big.NewInt(900000), 0,
	)
	if err == nil || !strings.Contains(err.Error(), "single-route input requires exactly one leg") {
		t.Fatalf("buildFillPlan error = %v, want single-route rejection", err)
	}
	if got != nil {
		t.Fatalf("buildFillPlan = %+v, want nil", got)
	}
}

// The tolerant client decodes a dropped or renamed orderStatus as "" instead of failing. Treating that
// as terminal used to mark the order failed, which the store re-arms, so the fill was re-submitted.
func TestExecution_ReconcileUnknownStatusRetainsOrder(t *testing.T) {
	for _, status := range []string{"", "brand-new-status"} {
		t.Run(fmt.Sprintf("status %q", status), func(t *testing.T) {
			st := newStore(func() time.Time { return time.Unix(0, 0) })
			st.upsertQueued(queuedOrder{OrderID: "o1", QuoteID: "q1"})
			st.markStatus("o1", statusSubmitted, common.HexToHash("0x1"), "")
			be := &fakeBackend{order: &backendOrder{OrderID: "o1", OrderStatus: status}}
			e := newExec(t, st, be, &fakeTxm{})

			e.reconcileTerminalStatus(t.Context(), "o1")

			if got := st.order("o1").Status; got != statusSubmitted {
				t.Fatalf("status = %q, want %q", got, statusSubmitted)
			}
		})
	}
}

func TestExecutionDoesNotResubmitPaidOrUncertainFailures(t *testing.T) {
	for _, outcome := range []txmanager.Outcome{txmanager.OutcomeReverted, txmanager.OutcomeTrackingStopped} {
		t.Run(string(outcome), func(t *testing.T) {
			st, be := fillFixtures(t)
			hash := common.HexToHash("0x1234")
			txm := &fakeTxm{result: txmanager.Result{Outcome: outcome, Hash: hash, Err: errors.New("fill failed")}}
			e := newExec(t, st, be, txm)
			for range 5 {
				syncCycle(t.Context(), e)
			}
			if txm.calls != 1 {
				t.Fatalf("sends = %d, want 1", txm.calls)
			}
			if got := st.order("o1"); got == nil || got.TxHash != hash {
				t.Fatalf("lost tracking hash: %+v", got)
			}
		})
	}
}

func TestExecutionRetriesAbandonedFillAfterPollInterval(t *testing.T) {
	for _, tc := range []struct {
		name         string
		yaml         string
		pollInterval time.Duration
	}{
		{name: "default", pollInterval: 3 * time.Second},
		{name: "custom", yaml: "pollIntervalMs: 12000\n", pollInterval: 12 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseCfg(t, minimalConfig+"solverMode: internal\n"+tc.yaml)
			if err != nil {
				t.Fatal(err)
			}
			st, be := fillFixtures(t)
			now := time.Unix(0, 0)
			st.now = func() time.Time { return now }
			txm := &fakeTxm{result: abandonedTxResult()}
			_, e := buildServices(cfg, 1, st, nil, txm, nil,
				fixedFillStrategy{plan: baseFillPlan()}, logr.Discard())
			e.backend = be
			e.vaults = []recoveryVault{{Adapter: vlt}}
			e.reader = &fakeRecoveryReader{
				chainTime: time.Unix(0, 0),
				permInv:   []solverInventory{testInventory(vlt, tIn, tOut, maxUint256(), maxUint256())},
				quoteOut:  map[common.Address]*big.Int{tOut: big.NewInt(900000)},
			}
			e.now = st.now
			be.order.OrderStatus = "open"
			syncCycle(t.Context(), e)
			if active, _ := st.activeOrderMetrics(); active != 1 {
				t.Fatalf("active obligations during retry wait = %d, want 1", active)
			}
			now = now.Add(tc.pollInterval - time.Millisecond)
			syncCycle(t.Context(), e)
			if txm.calls != 1 {
				t.Fatalf("sends before poll interval = %d, want 1", txm.calls)
			}
			if st.order("o1").TxHash != txm.result.Hash {
				t.Fatal("abandoned fill tracking hash was cleared before retry admission")
			}
			now = now.Add(time.Millisecond)
			syncCycle(t.Context(), e)
			if txm.calls != 2 {
				t.Fatalf("sends after abandonment and poll interval = %d, want 2", txm.calls)
			}
			for range 5 {
				now = now.Add(tc.pollInterval)
				syncCycle(t.Context(), e)
			}
			if txm.calls != 4 {
				t.Fatalf("sends after retry budget exhausted = %d, want initial plus three retries", txm.calls)
			}
		})
	}
}

// Discount inventory read at fill time carries the block the backend read its maxAssets at, so the
// snapshot rule applies to capacities that offer a discount alternative too.
func TestExecution_DiscountInventoriesCarrySnapshotBlock(t *testing.T) {
	_, be := fillFixtures(t)
	be.discounts = &discountsResponse{Discounts: []discountListItem{{DiscountPrecision: "1000000",
		DiscountID: "0x00000000000000000000000000000000000000000000000000000000000000ab",
		Adapter:    vlt.Hex(), TokenToRedeem: tIn.Hex(), Collateral: tOut.Hex(), CollateralDecimals: 6,
		Discount: "500", Deadline: 4_102_444_800, MaxAssets: "10000000",
		BlockNumber: 4242,
	}}}
	e := newExec(t, newStore(func() time.Time { return time.Unix(0, 0) }), be, &fakeTxm{})

	inv := discountInventoriesFor(t, e, nil)

	if len(inv) != 1 || inv[0].BlockNumber != 4242 {
		t.Fatalf("discount inventory = %+v, want one item at block 4242", inv)
	}
}
