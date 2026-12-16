package rfq

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/connector/connectortest"
	"github.com/symbioticfi/vault-solver/internal/solvers/merkle/filler/fillertest"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/permit/permittest"
)

func TestPermitAwardSimulatesAndSubmitsExecutorWithOriginalRecipeCaller(t *testing.T) {
	sender := &fillertest.Sender{}
	s, backend, capacity := awardSolver(t, sender)
	original := s.Workflow.Filler
	backend.rows[0].SetHasPermit(true)
	if intent, err := s.pollAwards(t.Context(), true); err != nil || intent != nil {
		t.Fatalf("permit submitted without permit support: %v", err)
	}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api-internal/v1/orders/award/permit" || r.URL.Query().Get("filler") != strings.ToLower(original.Hex()) {
			t.Error("permit query did not use awarded executor")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"permitSignature":"0x` + strings.Repeat("11", 64) + `1b"}`))
	}))
	defer endpoint.Close()
	s.permits = permittest.New(t, endpoint.URL, original, common.HexToAddress("0x852"), true)
	fixture := s.Workflow.Chain.(*connectortest.Chain)
	method := executor.NewExecutor().GetABI().Methods["fillWithPreCalls"]
	fixture.OuterSelector = [4]byte(method.ID)
	intent, err := s.pollAwards(t.Context(), true)
	if err != nil || intent == nil {
		t.Fatalf("permit fill missing: %v, skipped %v", err, s.skipped)
	}
	if s.Workflow.Filler != original || fixture.RecipeCaller != original || fixture.OuterCalls != 1 || !bytes.Equal(intent.Data, fixture.OuterData) {
		t.Fatal("permit simulation changed the recipe identity or target")
	}
	args, err := method.Inputs.Unpack(intent.Data[4:])
	if err != nil {
		t.Fatal(err)
	}
	calls := *abi.ConvertType(args[5], new([]executor.IExecutorPreCall)).(*[]executor.IExecutorPreCall)
	if len(calls) != 1 || calls[0].Target != connectortest.TokenIn || !calls[0].AllowFailure || calls[0].Value.Sign() != 0 {
		t.Fatal("incorrect permit pre-call")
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
