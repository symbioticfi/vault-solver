package rfq

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/connector/connectortest"
	"github.com/symbioticfi/vault-solver/internal/solvers/merkle/filler/fillertest"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/permit/permittest"
)

func TestPermitAwardSimulatesAndSubmitsExecutorWithOriginalRecipeCaller(t *testing.T) {
	for _, tc := range []struct {
		amount, method string
		selector       [4]byte
	}{
		{"EXACT", "fillWithPermit", [4]byte{0x07, 0xa3, 0xff, 0x9f}},
		{"FULL", "fillWithFullPermit", [4]byte{0x99, 0x95, 0x0a, 0x04}},
	} {
		t.Run(tc.amount, func(t *testing.T) {
			testPermitAward(t, tc.amount, tc.method, tc.selector)
		})
	}
}

func testPermitAward(t *testing.T, amount, methodName string, selector [4]byte) {
	t.Helper()
	sender := &fillertest.Sender{}
	s, backend, capacity := awardSolver(t, sender)
	original := s.Workflow.Filler
	var lookups atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups.Add(1)
		if r.URL.Path != "/api-internal/v1/orders/award/permit" || r.URL.Query().Get("filler") != strings.ToLower(original.Hex()) {
			t.Error("permit query did not use awarded executor")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"permitSignature":"0x` + strings.Repeat("11", 32) + strings.Repeat("22", 32) + `1b","permitAmount":"` + amount + `"}`))
	}))
	defer endpoint.Close()
	s.permits = permittest.New(t, endpoint.URL, original, common.HexToAddress("0x852"))
	if intent, err := s.pollAwards(t.Context(), false); err != nil || intent != nil || lookups.Load() != 0 {
		t.Fatalf("reservation requested a permit: %v", err)
	}
	fixture := s.Workflow.Chain.(*connectortest.Chain)
	method := executor.NewExecutor().GetABI().Methods[methodName]
	fixture.OuterSelector = selector
	intent, err := s.pollAwards(t.Context(), true)
	if err != nil || intent == nil || lookups.Load() != 1 {
		t.Fatalf("permit fill missing: %v, skipped %v", err, s.skipped)
	}
	if s.Workflow.Filler != original || fixture.RecipeCaller != original || fixture.OuterCalls != 1 || !bytes.Equal(intent.Data, fixture.OuterData) {
		t.Fatal("permit simulation changed the recipe identity or target")
	}
	if len(intent.Data) < 4 || !bytes.Equal(intent.Data[:4], fixture.OuterSelector[:]) {
		t.Fatalf("wrong %s selector", methodName)
	}
	args, err := method.Inputs.Unpack(intent.Data[4:])
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 8 || args[5] != uint8(27) || args[6] != [32]byte(bytes.Repeat([]byte{0x11}, 32)) || args[7] != [32]byte(bytes.Repeat([]byte{0x22}, 32)) {
		t.Fatal("permit signature mismatch")
	}
	signed, err := orderTupleArgs.Pack(args[0])
	if err != nil || !bytes.Equal(signed, common.FromHex(backend.rows[0].GetEncodedOrder())) || !bytes.Equal(args[1].([]byte), common.FromHex(backend.rows[0].GetProtocolSignature())) {
		t.Fatalf("permit changed the signed order or protocol signature: %v", err)
	}
	encoded, err := executorCallsArgs.Unpack(args[4].([]byte))
	if err != nil {
		t.Fatal(err)
	}
	recipes := *abi.ConvertType(encoded[0], new([]executorCall)).(*[]executorCall)
	if len(recipes) != 1 || recipes[0].Target != fillertest.RecipeExecutor {
		t.Fatal("permit changed the workflow's recipe callback")
	}
	if err := s.Submit(t.Context(), intent); err != nil {
		t.Fatal(err)
	}
	if sender.Request.To != original || !bytes.Equal(sender.Request.Data, fixture.OuterData) {
		t.Fatal("sent target or calldata differs from simulation")
	}
	if held := s.Reservations(nil)[capacity]; held == nil || held.Int64() != 456 {
		t.Fatalf("wrong reserved capacity %v", held)
	}
}

func TestMerkleOrdinaryApprovalRequiresExplicitNull(t *testing.T) {
	s, _, _ := awardSolver(t, &fillertest.Sender{})
	invalid := []string{
		`{}`,
		`{"permitSignature":null}`,
		`{"permitSignature":null,"permitAmount":"FULL"}`,
		`{"permitSignature":"0x` + strings.Repeat("11", 64) + `1b","permitAmount":null}`,
		`{"permitSignature":"0x` + strings.Repeat("11", 64) + `1b","permitAmount":"OTHER"}`,
	}
	var lookups atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if i := int(lookups.Add(1)) - 1; i < len(invalid) {
			_, _ = w.Write([]byte(invalid[i]))
			return
		}
		_, _ = w.Write([]byte(`{"permitSignature":null,"permitAmount":null}`))
	}))
	defer endpoint.Close()
	s.permits = permittest.New(t, endpoint.URL, s.Workflow.Filler, common.HexToAddress("0x852"))
	for i := range invalid {
		if intent, err := s.pollAwards(t.Context(), true); err != nil || intent != nil || int(lookups.Load()) != i+1 {
			t.Fatalf("malformed permit response %d reached fill: %v", i, err)
		}
	}
	intent, err := s.pollAwards(t.Context(), true)
	if err != nil || intent == nil || int(lookups.Load()) != len(invalid)+1 || !bytes.HasPrefix(intent.Data, executorBinding.GetABI().Methods["fill"].ID) {
		t.Fatalf("ordinary fill missing: %v, skipped %v", err, s.skipped)
	}
}
