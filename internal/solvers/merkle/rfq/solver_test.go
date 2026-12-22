package rfq

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/symbioticfi/vault-solver/internal/solvers/merkle/filler"
	"github.com/symbioticfi/vault-solver/internal/solvers/merkle/filler/fillertest"
	"github.com/symbioticfi/vault-solver/internal/tokenpolicy"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"
	"github.com/go-logr/logr/funcr"
	"github.com/symbioticfi/merkle-executor/sdk/transaction"
	morphoexecutor "github.com/symbioticfi/vault-solver/api/bindings/morpho/executor"
	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/api/rfqbackend"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/connector"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/connector/connectortest"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/execution"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"gopkg.in/yaml.v3"
)

var vlt, tIn, tOut = connectortest.Venue, connectortest.TokenIn, connectortest.TokenOut

type fakeBackend struct {
	discount      *discounts.Resolved
	resolved      map[string]*discounts.Resolved
	rows          []rfqbackend.OrdersResponseOrdersInner
	ordersErr     error
	listed        *discounts.List
	reads         int
	beforeOrders  func()
	beforeResolve func(context.Context) error
}

func (b *fakeBackend) orders(context.Context, string) ([]rfqbackend.OrdersResponseOrdersInner, error) {
	if b.beforeOrders != nil {
		b.beforeOrders()
	}
	b.reads++
	return b.rows, b.ordersErr
}
func (b *fakeBackend) listDiscounts(context.Context) (*discounts.List, error) {
	b.reads++
	return b.listed, nil
}
func (b *fakeBackend) resolveDiscount(ctx context.Context, id, _ string) (*discounts.Resolved, error) {
	b.reads++
	if b.beforeResolve != nil {
		if err := b.beforeResolve(ctx); err != nil {
			return nil, err
		}
	}
	if b.resolved != nil {
		return b.resolved[id], nil
	}
	return b.discount, nil
}

func TestEmptyOrderPollReportsOnlySuccess(t *testing.T) {
	backend := &fakeBackend{}
	var observed []time.Time
	workflow := connectorExecutionFixture(t, connectortest.DiscountFixture()).workflow
	s := &Solver{
		Engine:  &filler.Engine{Workflow: workflow, Routes: connector.NewRoutes(workflow, []common.Address{common.HexToAddress("0x43")}), Sender: &fillertest.Sender{}},
		backend: backend, observeOrderPoll: func(at time.Time) { observed = append(observed, at) },
	}
	s.LaneReady = func() bool { return true }
	if _, err := s.pollAwards(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 1 || observed[0].IsZero() {
		t.Fatalf("empty successful poll observations = %v", observed)
	}
	backend.ordersErr = errors.New("backend unavailable")
	if _, err := s.pollAwards(t.Context(), true); !errors.Is(err, backend.ordersErr) {
		t.Fatalf("failed poll returned %v, want %v", err, backend.ordersErr)
	}
	if len(observed) != 1 {
		t.Fatalf("failed poll recorded success: %v", observed)
	}
	if s.CanQuote(observed[0].Add(filler.ConfirmationPatience)) {
		t.Fatal("failed poll kept stale quotes available")
	}

	backend.ordersErr = nil
	if _, err := s.pollAwards(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if len(observed) != 2 || !s.CanQuote(observed[1]) {
		t.Fatalf("successful poll did not resume quotes: %v", observed)
	}
}

func awardRow(t *testing.T, order executor.IReactorOrder) rfqbackend.OrdersResponseOrdersInner {
	t.Helper()
	data, err := orderTupleArgs.Pack(order)
	if err != nil {
		t.Fatal(err)
	}
	encoded, sig := hexutil.Encode(data), "0x9192"
	return rfqbackend.OrdersResponseOrdersInner{OrderId: "award", OrderStatus: "open", EncodedOrder: &encoded, ProtocolSignature: &sig}
}

func TestAwardSizingOnlyUsesSignedTuple(t *testing.T) {
	order, _, _ := connectorExecutionAward(common.HexToAddress("0x10"))
	for _, tc := range []struct {
		name   string
		mutate func(*executor.IReactorOrder)
		want   string
	}{
		{"valid", func(*executor.IReactorOrder) {}, ""},
		{"different filler", func(o *executor.IReactorOrder) { o.Filler = vlt }, "order filler " + vlt.Hex() + " is not this filler"},
		{"zero input", func(o *executor.IReactorOrder) { o.Request.AmountIn = new(big.Int) }, "order input amount 0 is not a positive uint256"},
		{"deadline overflow", func(o *executor.IReactorOrder) { o.Request.Deadline = new(big.Int).Lsh(big.NewInt(1), 255) }, "is not a positive int64"},
		{"missing output", func(o *executor.IReactorOrder) { o.Outputs = nil }, "order has no outputs"},
		{"split output tokens", func(o *executor.IReactorOrder) {
			o.Outputs = append(o.Outputs, executor.IReactorOutput{Token: tIn, Amount: big.NewInt(1), Recipient: vlt})
		}, "order output 1 pays " + tIn.Hex() + ", not the first output's token " + tOut.Hex()},
		{"zero payment", func(o *executor.IReactorOrder) { o.Outputs[0].Amount = new(big.Int) }, "order output 0 amount 0 is not positive"},
		{"payment overflow", func(o *executor.IReactorOrder) { o.Outputs[0].Amount = new(big.Int).Lsh(big.NewInt(1), 256) }, "uint256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, _, _ := connectorExecutionAward(order.Filler)
			tc.mutate(&o)
			_, total, err := orderTerms(o, order.Filler)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error=%v want %s", err, tc.want)
				}
				return
			}
			if err != nil || total.Int64() != 456 {
				t.Fatalf("total=%v error=%v", total, err)
			}
			row := awardRow(t, o)
			row.Input.Amount = "999999999" // Display metadata cannot resize the signed award.
			decoded, signature, err := decodeOrder(row, order.Filler)
			if err != nil || !reflect.DeepEqual(decoded, o) || !bytes.Equal(signature, []byte{0x91, 0x92}) {
				t.Fatalf("decoded award changed: %v", err)
			}
		})
	}
}

func awardSolver(t *testing.T, sender *fillertest.Sender) (*Solver, *fakeBackend, liquidlane.CapacityID) {
	t.Helper()
	f := connectorExecutionFixture(t, connectortest.DiscountFixture())
	order, _, backend := connectorExecutionAward(f.workflow.Filler)
	backend.rows = []rfqbackend.OrdersResponseOrdersInner{awardRow(t, order)}
	backend.listed = &discounts.List{Discounts: []discounts.ListItem{{
		DiscountPrecision: connector.PrecisionText, Adapter: vlt.Hex(), TokenToRedeem: tIn.Hex(),
		Collateral: tOut.Hex(), DiscountID: connectortest.DiscountID().Hex(), MaxAssets: "1000",
	}}}
	s := &Solver{Engine: &filler.Engine{
		Workflow: f.workflow, Routes: connector.NewRoutes(f.workflow, []common.Address{f.reader.RecipeExecutor}),
		Sender: sender, Spends: connector.NewSpendLedger(), LaneReady: func() bool { return true },
	}, backend: backend}
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s, backend, liquidlane.NewCapacityID(1, f.reader.RecipeAccount, tOut)
}

// The recipe fixture's caller and payment recipient is morphoExecutor here, not the order's filler.
func TestLoanAwardFillsThroughMorphoExecutor(t *testing.T) {
	s, backend, _ := awardSolver(t, &fillertest.Sender{})
	chain, binding := s.Workflow.Chain.(*connectortest.Chain), morphoexecutor.NewLiquidLaneMorphoExecutor()
	chain.OuterSelector = [4]byte(binding.GetABI().Methods["execute"].ID)
	s.morphoExecutor, s.Workflow.Filler = chain.Filler, common.HexToAddress("0x11")
	order, _, _ := connectorExecutionAward(s.Workflow.Filler)
	order.Outputs[0].Amount = big.NewInt(450)
	want := binding.PackExecute(morphoexecutor.IMorphoReactorOrder{
		Borrower: order.Swapper, Filler: s.morphoExecutor, AmountIn: order.Request.AmountIn,
		AmountOut: order.Request.Outputs[0].Amount, Nonce: big.NewInt(2), Deadline: order.Request.Deadline,
	}, order.SwapperSignature, morphoexecutor.Signature{V: 27}, nil)
	// The order and the authorization are words 0-7 and 9-11 of the execute arguments.
	morphoOrder := hexutil.Encode(slices.Concat(want[4:260], want[292:388]))
	row := awardRow(t, order)
	row.MorphoOrder = &morphoOrder
	competing := row
	competing.OrderId = "competing"
	backend.rows = []rfqbackend.OrdersResponseOrdersInner{row, competing}
	funding, err := execution.Transfer(tIn, vlt, big.NewInt(123))
	if err != nil {
		t.Fatal(err)
	}

	intents, err := s.pollAwardBatch(t.Context(), 16)
	if err != nil || len(intents) != 1 {
		t.Fatalf("planned %d of two orders for one loan, want 1: %v", len(intents), err)
	}
	got := intents[0]
	if got.To != s.morphoExecutor || chain.OuterCalls != 1 || !bytes.Equal(got.Data, chain.OuterData) {
		t.Fatalf("fill for %s was not simulated on morphoExecutor", got.To.Hex())
	}
	// Up to its calls, whose count is the last word of want.
	if !bytes.HasPrefix(got.Data, want[:len(want)-32]) || !bytes.Contains(got.Data, funding.Data) {
		t.Fatalf("fill = %x, want %x and funding %x", got.Data, want, funding.Data)
	}
}

func TestAwardsStayReservedDuringSigningAndFillSequentially(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sender := &fillertest.Sender{Result: fillertest.Confirmed()}
	s, backend, capacity := awardSolver(t, sender)
	first, second := backend.rows[0], backend.rows[0]
	second.OrderId = "second-award"
	backend.beforeOrders = func() {
		if backend.reads > 0 {
			backend.rows = []rfqbackend.OrdersResponseOrdersInner{first, second}
		}
	}
	release := make(chan struct{})
	started := make(chan string, 2)
	sender.Before = func(transaction.ExecutionRequest) {
		orderID := s.Pending().OrderID
		started <- orderID
		if orderID == first.OrderId {
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	polled := make(chan time.Time, 3)
	s.observeOrderPoll = func(at time.Time) { polled <- at }
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	defer func() { cancel(); <-done }()
	select {
	case orderID := <-started:
		if orderID != first.OrderId {
			t.Fatalf("sent %s first", orderID)
		}
	case <-ctx.Done():
		t.Fatal("first award did not reach the signer")
	}
	<-polled
	select {
	case <-polled:
	case <-ctx.Done():
		t.Fatal("signing blocked award polling")
	}
	if held := s.Reservations(nil)[capacity]; !s.CanQuote(time.Now()) || held == nil || held.Int64() != 912 {
		t.Fatalf("quotes must stay available against the unreserved balance, held %v", held)
	}
	close(release)
	select {
	case orderID := <-started:
		if orderID != second.OrderId || !s.Spends.Finalized(first.OrderId) {
			t.Fatalf("unexpected next award %s", orderID)
		}
	case <-ctx.Done():
		t.Fatal("second award did not reach the signer")
	}
}

func TestWholeAwardRequiresVenueAndAdvertisedCapacity(t *testing.T) {
	for _, capacity := range []string{"advertised", "onchain"} {
		t.Run(capacity, func(t *testing.T) {
			f := connectorExecutionFixture(t, connectortest.DiscountFixture())
			order, selected, backend := connectorExecutionAward(f.workflow.Filler)
			if capacity == "advertised" {
				selected.MaxAssets = big.NewInt(455)
			} else {
				f.reader.Remaining = big.NewInt(455)
			}
			if _, err := buildFill(t.Context(), f.workflow, order, nil, nil, []filler.Leg{{Source: selected}}, backend); err == nil || !strings.Contains(err.Error(), "whole award") {
				t.Fatalf("capacity accepted: %v", err)
			}
			if f.reader.OuterCalls != 0 {
				t.Fatal("underfunded award simulated or submitted")
			}
		})
	}
}

func prepareAtHead(t *testing.T, s *Solver, row rfqbackend.OrdersResponseOrdersInner, listed []discounts.ListItem) (*filler.Intent, error) {
	t.Helper()
	observed, err := s.Observe(t.Context())
	if err != nil {
		return nil, err
	}
	return s.planAward(t.Context(), row, listed, observed, false, s.Inventory)
}

func TestPrepareCountsHeaderLatencyAgainstDeadline(t *testing.T) {
	f := connectorExecutionFixture(t, connectortest.DiscountFixture())
	chainTime := time.Now().Add(time.Hour).Truncate(time.Second)
	f.reader.Header.Time = uint64(chainTime.Unix())
	order, _, backend := connectorExecutionAward(f.workflow.Filler)
	order.Request.Deadline = big.NewInt(chainTime.Add(10 * time.Second).Unix())
	s := Solver{Engine: &filler.Engine{Routes: connector.NewRoutes(f.workflow, []common.Address{common.HexToAddress("0x43")}), Workflow: f.workflow}, backend: backend}
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.reader.HeaderDelay = 250 * time.Millisecond
	f.reader.HeaderStarted = time.Time{}
	backend.rows = []rfqbackend.OrdersResponseOrdersInner{awardRow(t, order)}
	backend.listed = &discounts.List{Discounts: []discounts.ListItem{{DiscountPrecision: connector.PrecisionText, Adapter: vlt.Hex(), TokenToRedeem: tIn.Hex(), Collateral: tOut.Hex(), DiscountID: connectortest.DiscountID().Hex(), MaxAssets: "900"}}}
	intent, err := s.pollAwards(t.Context(), true)
	observedAt := f.reader.HeaderStarted
	if err != nil || intent == nil {
		t.Fatalf("prepare: intent=%v err=%v", intent, err)
	}
	if observedAt.IsZero() || intent.Deadline.After(observedAt.Add(10*time.Second+100*time.Millisecond)) {
		t.Fatalf("preparation extended the award deadline: got %v, header started %v", intent.Deadline, observedAt)
	}
}

func TestFailedOrderPollKeepsReservations(t *testing.T) {
	s, backend, capacity := awardSolver(t, &fillertest.Sender{Unsigned: true, SubmitErr: context.DeadlineExceeded})
	intent, err := s.pollAwards(t.Context(), true)
	if err != nil || intent == nil {
		t.Fatalf("expected an executable award: %v", err)
	}
	if err := s.Submit(t.Context(), intent); !errors.Is(err, context.DeadlineExceeded) || s.Pending() != nil {
		t.Fatalf("unsigned failure did not release signer ownership: %v", err)
	}
	backend.listed = nil // The held award only needs discounts for preparation.
	refreshed := false
	s.observeOrderPoll = func(time.Time) { refreshed = true }
	if _, err := s.pollAwards(t.Context(), true); err == nil || !refreshed {
		t.Fatalf("preparation's failed discount lookup should preserve the refresh: %v", err)
	}
	backend.rows = nil
	backend.ordersErr = errors.New("orders feed unavailable")
	if _, err := s.pollAwards(t.Context(), false); !errors.Is(err, backend.ordersErr) {
		t.Fatal(err)
	}
	if held := s.Reservations(nil)[capacity]; held == nil || held.Int64() != 456 {
		t.Fatalf("failed poll released a queued award: %v", held)
	}
	backend.ordersErr = nil
	if _, err := s.pollAwards(t.Context(), false); err != nil || len(s.Reservations(nil)) != 0 {
		t.Fatalf("complete poll did not release a closed award: %v", err)
	}
}

func TestSlowSplitBacklogKeepsRefreshAndPreparationIndependent(t *testing.T) {
	for _, slow := range []string{"reservation", "preparation"} {
		t.Run(slow, func(t *testing.T) {
			workflow, chains, provider := fillertest.WorkflowPair(t, [4]byte(executorBinding.GetABI().Methods["fill"].ID))
			order, _, backend := connectorExecutionAward(workflow.Filler)
			for i := range provider.Listed {
				provider.Listed[i].MaxAssets = "100"
			}
			backend.listed, backend.resolved = &discounts.List{Discounts: provider.Listed}, provider.ResolvedByID
			large := awardRow(t, order)
			for i := range 32 {
				large.OrderId = fmt.Sprintf("large-%d", i)
				backend.rows = append(backend.rows, large)
			}
			order.Request.AmountIn, order.Outputs[0].Amount = big.NewInt(100), big.NewInt(98)
			backend.rows = append(backend.rows, awardRow(t, order))
			var reads int
			s := &Solver{Engine: &filler.Engine{
				Workflow: workflow, Spends: connector.NewSpendLedger(), LaneReady: func() bool { return true },
				Routes: connector.NewRoutes(workflow, []common.Address{fillertest.RecipeExecutor, fillertest.SecondRecipeExecutor}),
				Decimals: func(ctx context.Context, _ common.Address) (int, error) {
					reads++
					if reads == 1 && slow == "reservation" {
						<-ctx.Done()
						return 0, ctx.Err()
					}
					return 18, nil
				},
			}, backend: backend}
			if err := s.Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			if slow == "preparation" {
				backend.beforeResolve = func(ctx context.Context) error {
					if !s.CanQuote(time.Now()) {
						t.Error("award refresh was not published before preparation")
					}
					<-ctx.Done()
					return ctx.Err()
				}
			}
			intent, err := s.pollAwardsWithin(t.Context(), true, 150*time.Millisecond)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected %s timeout: %v", slow, err)
			}
			wantQuote := slow == "preparation"
			if s.CanQuote(time.Now()) != wantQuote || (intent == nil) != wantQuote {
				t.Fatalf("%s timeout coupled quote freshness and fill preparation: intent=%v", slow, intent)
			}
			wantReads := 4
			if slow == "reservation" {
				wantReads++ // The timed-out pricing read was retried with the preparation budget.
			}
			backend.beforeResolve = nil
			if next, err := s.pollAwards(t.Context(), true); err != nil || next == nil || reads != wantReads {
				t.Fatalf("unchanged split inventory was repriced across %d awards: reads=%d intent=%v err=%v", len(backend.rows), reads, next, err)
			}
			for _, change := range []func(){
				func() { backend.listed.Discounts[0].MaxAssets = "99" },
				func() { chains[0].Header.Extra = []byte{1} },
			} {
				change()
				wantReads += 4
				if _, err := s.pollAwards(t.Context(), false); err != nil || reads != wantReads {
					t.Fatalf("changed split inventory must be read once: reads=%d want=%d err=%v", reads, wantReads, err)
				}
			}
		})
	}
}

func TestConfigKeepsMerkleSeparateFromAdapterSolver(t *testing.T) {
	valid := `backendUrl: https://rfq.example
executor: "0x0000000000000000000000000000000000000010"
recipeExecutors: ["0x0000000000000000000000000000000000000043"]
curator: {url: https://curator.example/api/v1}
`
	for _, tc := range []struct {
		name, text string
		valid      bool
	}{
		{"valid", valid, true},
		{"no adapters", valid + "adapters: []\n", false},
		{"no old mode", valid + "solverMode: internal\n", false},
		{"no quoting", valid + "listenAddr: ':8080'\n", false},
		{"no strategies", valid + "strategy: {name: default}\n", false},
		{"obsolete recovery store", valid + "stateDir: /persistent/rfq-merkle\n", false},
		{"zero executor", strings.ReplaceAll(valid, "0000000010", "0000000000"), false},
		{"unsafe source", strings.ReplaceAll(valid, "https://rfq.example", "https://secret@rfq.example"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var node yaml.Node
			if err := yaml.Unmarshal([]byte(tc.text), &node); err != nil {
				t.Fatal(err)
			}
			_, err := parseConfig(node)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
		})
	}
}

func TestPrepareRequiresConnectorPrecision(t *testing.T) {
	for _, precision := range []string{"", "1000000", "10000"} {
		t.Run("precision_"+precision, func(t *testing.T) {
			f := connectorExecutionFixture(t, connectortest.DiscountFixture())
			order, _, backend := connectorExecutionAward(f.workflow.Filler)
			s := Solver{Engine: &filler.Engine{Routes: connector.NewRoutes(f.workflow, []common.Address{common.HexToAddress("0x43")}), Workflow: f.workflow, Spends: connector.NewSpendLedger()}, backend: backend}
			if err := s.Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			item := discounts.ListItem{DiscountPrecision: precision, Adapter: vlt.Hex(), TokenToRedeem: tIn.Hex(),
				Collateral: tOut.Hex(), DiscountID: connectortest.DiscountID().Hex(), MaxAssets: "900"}
			intent, err := prepareAtHead(t, &s, awardRow(t, order), []discounts.ListItem{item})
			if err == nil || intent != nil || !strings.Contains(err.Error(), "1 with precision other than "+connector.PrecisionText) {
				t.Fatalf("precision %q: intent=%v err=%v", precision, intent, err)
			}
			if f.reader.OuterCalls != 0 {
				t.Fatal("wrong-domain discount reached simulation")
			}
		})
	}
}

func TestPlanAwardNamesTheFailedCheck(t *testing.T) {
	allowOther, err := tokenpolicy.New(tokenpolicy.Permissioned, []common.Address{common.HexToAddress("0xbad")})
	if err != nil {
		t.Fatal(err)
	}
	singleRoute, err := tokenpolicy.New(tokenpolicy.Permissioned, []common.Address{tIn})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name      string
		policy    tokenpolicy.Policy
		maxAssets string
		deadline  int64
		want      string
	}{
		{name: "token policy", policy: allowOther, maxAssets: "900", want: "token policy disallows input token " + tIn.Hex()},
		{name: "expired", maxAssets: "900", deadline: 1, want: "order expired: deadline 1 is not after chain time"},
		{name: "below required on a single route", policy: singleRoute, maxAssets: "455",
			want: "token policy requires a single route for " + tIn.Hex() + " [routes: " + vlt.Hex() + ": unreserved 455 below required 456]"},
		{name: "no capacity, no split", maxAssets: "0",
			want: "a split needs two connectors, 0 distinct listed [routes: " + vlt.Hex() + ": advertises no capacity]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := connectorExecutionFixture(t, connectortest.DiscountFixture())
			order, _, backend := connectorExecutionAward(f.workflow.Filler)
			if tc.deadline != 0 {
				order.Request.Deadline = big.NewInt(tc.deadline)
			}
			s := Solver{Engine: &filler.Engine{Routes: connector.NewRoutes(f.workflow, []common.Address{common.HexToAddress("0x43")}), Workflow: f.workflow, Spends: connector.NewSpendLedger()}, backend: backend, tokenPolicy: tc.policy}
			if err := s.Initialize(t.Context()); err != nil {
				t.Fatal(err)
			}
			item := discounts.ListItem{DiscountPrecision: connector.PrecisionText, Adapter: vlt.Hex(), TokenToRedeem: tIn.Hex(),
				Collateral: tOut.Hex(), DiscountID: connectortest.DiscountID().Hex(), MaxAssets: tc.maxAssets}
			intent, err := prepareAtHead(t, &s, awardRow(t, order), []discounts.ListItem{item})
			if err == nil || intent != nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("intent=%v err=%v, want %q", intent, err, tc.want)
			}
		})
	}
}

func TestAwardSkipLogsAtInfoOnlyWhenTheCheckChanges(t *testing.T) {
	var levels []string
	ctx := observability.WithLogger(t.Context(), funcr.NewJSON(func(obj string) {
		var line struct {
			V      int    `json:"level"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(obj), &line); err != nil {
			t.Fatal(err)
		}
		levels = append(levels, fmt.Sprintf("v%d %s", line.V, line.Reason))
	}, funcr.Options{Verbosity: 1}))
	s, backend, _ := awardSolver(t, &fillertest.Sender{})
	pass := awardPass{orderID: "award", reserve: true}
	elapsed := "fill deadline elapsed during preparation: order expiry 1000, chain time 990 observed 12ms ago"
	later := "fill deadline elapsed during preparation: order expiry 1000, chain time 1002 observed 1.5s ago"
	first := "0x0000000000000000000000000000000000000042: unreserved 455 below required 456"
	other := "0x0000000000000000000000000000000000000052: unreserved 455 below required 456"
	for _, reason := range []string{elapsed, elapsed, later, first, other} {
		s.logSkip(ctx, pass, reason)
	}
	// Only the values changed, then the route did.
	if want := []string{"v0 " + elapsed, "v1 " + elapsed, "v1 " + later, "v0 " + first, "v0 " + other}; !slices.Equal(levels, want) {
		t.Fatalf("levels = %v, want %v", levels, want)
	}
	backend.rows = nil
	if _, err := s.pollAwards(t.Context(), false); err != nil || len(s.skipped) != 0 {
		t.Fatalf("complete poll kept skip state for a closed award: %v %v", s.skipped, err)
	}
}

func TestAwardFeedSkipsAndReleasesAreLogged(t *testing.T) {
	var lines []string
	ctx := observability.WithLogger(t.Context(), funcr.NewJSON(func(obj string) {
		var line struct {
			Msg     string `json:"msg"`
			OrderID string `json:"orderId"`
			Reason  string `json:"reason"`
			Error   string `json:"error"`
		}
		if err := json.Unmarshal([]byte(obj), &line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, strings.Join([]string{line.Msg, line.OrderID, line.Reason + line.Error}, "|"))
	}, funcr.Options{Verbosity: 1}))
	s, backend, _ := awardSolver(t, &fillertest.Sender{})
	unnamed := backend.rows[0]
	unnamed.OrderId = ""
	backend.rows = append(backend.rows, backend.rows[0], unnamed)
	if _, err := s.pollAwards(ctx, false); err != nil || !s.Spends.Queued("award") {
		t.Fatalf("award was not reserved: %v", err)
	}
	backend.rows = nil
	if _, err := s.pollAwards(ctx, false); err != nil || s.Spends.Queued("award") {
		t.Fatalf("closed award kept its reservation: %v", err)
	}
	for _, want := range []string{
		"RFQ award skipped|award|repeated in the awarded orders feed",
		"RFQ award skipped||awarded order has no orderId",
		"RFQ award reservation released|award|order left the awarded orders feed",
	} {
		if !slices.Contains(lines, want) {
			t.Fatalf("missing log %q in %v", want, lines)
		}
	}
}
