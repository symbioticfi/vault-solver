//go:build integration

package rfq

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/go-logr/logr/testr"
	"github.com/symbioticfi/merkle-executor/sdk/signer"
	"github.com/symbioticfi/merkle-executor/sdk/transaction"
	"github.com/symbioticfi/vault-solver/api/rfqbackend"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/connector"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/discounts"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solvers/merkle/filler"
)

type awardAnvilBackend struct{ *ethclient.Client }

func (b awardAnvilBackend) TransactionSenderBalanceAt(ctx context.Context, from common.Address, at *big.Int) (*big.Int, error) {
	return b.BalanceAt(ctx, from, at)
}

func TestAnvilTwoAwardsIn12SecondBlock(t *testing.T) {
	f := newOuterFillEVM(t)
	f.send(f.signer, tOut, "FixtureToken", "mint", f.account, big.NewInt(90))
	f.send(f.account, tOut, "FixtureToken", "approve", vlt, big.NewInt(180))
	f.send(f.signer, tIn, "FixtureToken", "mint", f.signer, big.NewInt(100))
	f.send(f.signer, tIn, "FixtureToken", "approve", f.reactor, big.NewInt(200))
	first := awardRow(t, f.order)
	firstSig := hexutil.Encode(f.protocolSignature)
	first.ProtocolSignature = &firstSig
	f.order.Request.Nonce = new(big.Int).Add(f.order.Request.Nonce, big.NewInt(1))
	secondSig := hexutil.Encode(signOuterFillOrder(t, f.key, f.reactor, &f.order))
	second := awardRow(t, f.order)
	second.OrderId = "another-award"
	second.ProtocolSignature = &secondSig
	f.backend.rows = []rfqbackend.OrdersResponseOrdersInner{first, second}
	f.backend.listed = &discounts.List{Discounts: []discounts.ListItem{{
		DiscountID: f.selected.DiscountID.Hex(), Adapter: vlt.Hex(), MaxAssets: "180",
		DiscountPrecision: "100000000", Discount: "10000000", TokenToRedeem: tIn.Hex(),
		Collateral: tOut.Hex(), CollateralDecimals: 6, Deadline: f.backend.discount.Discount.Deadline,
	}}}
	signing, err := signer.NewFromHexKey(hexutil.Encode(crypto.FromECDSA(f.key)))
	if err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		type bundle struct {
			Transactions []hexutil.Bytes `json:"txs"`
		}
		var rpc struct {
			Method string    `json:"method"`
			Params [1]bundle `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&rpc); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if rpc.Method == "web3_clientVersion" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":"mock-builder"}`))
			return
		}
		if rpc.Method != "eth_sendBundle" || len(rpc.Params[0].Transactions) != 2 {
			http.Error(w, "expected both awards in one bundle", http.StatusBadRequest)
			return
		}
		for _, raw := range rpc.Params[0].Transactions {
			var tx types.Transaction
			if err := tx.UnmarshalBinary(raw); err != nil || f.client.SendTransaction(r.Context(), &tx) != nil {
				http.Error(w, "invalid transaction", http.StatusBadRequest)
				return
			}
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"bundleHash":"0x0100000000000000000000000000000000000000000000000000000000000000"}}`))
	}))
	t.Cleanup(relay.Close)
	router, err := transaction.NewBundleRouter(1, []string{relay.URL}, "")
	if err != nil {
		t.Fatal(err)
	}

	log := testr.New(t)
	manager, err := transaction.New(awardAnvilBackend{f.client}, signing, big.NewInt(1), transaction.Config{
		BundleRouter: router, MaxFeeGwei: 100, Confirmations: 1, PollInterval: 100 * time.Millisecond, ShutdownTimeout: 2 * time.Second,
	}, log)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	engine := &filler.Engine{
		Name: Name, Workflow: f.workflow, Routes: connector.NewRoutes(f.workflow, []common.Address{f.selected.RecipeExecutor}),
		Spends: connector.NewSpendLedger(), Sender: manager.Sender(Name), LaneReady: manager.Ready,
	}
	s := &Solver{Engine: engine, backend: f.backend}
	ctx, cancel := context.WithCancel(observability.WithLogger(t.Context(), log))
	managerDone := make(chan struct{})
	go func() { defer close(managerDone); manager.Start(ctx) }()
	t.Cleanup(func() { cancel(); <-managerDone })
	head, err := f.client.HeaderByNumber(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	parent := max(int64(head.Time)+1, time.Now().Unix()+1)
	f.rpcCall("evm_setAutomine", false)
	f.rpcCall("evm_setNextBlockTimestamp", parent)
	f.rpcCall("evm_mine")
	nonce, err := f.client.NonceAt(ctx, f.signer, nil)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-finished })
	slot := time.Unix(parent+12, 0)
	waitAwards(t, slot, func() bool {
		pending, err := f.client.PendingNonceAt(ctx, f.signer)
		return err == nil && pending == nonce+2
	})
	capacity := liquidlane.NewCapacityID(1, f.account, tOut)
	if held := engine.Reservations(nil)[capacity]; held == nil || held.Int64() != 180 ||
		!engine.Spends.InFlight(first.OrderId) || !engine.Spends.InFlight(second.OrderId) {
		t.Fatalf("both awards must hold their own spend before mining, aggregate=%v", held)
	}
	time.Sleep(time.Until(slot))
	f.rpcCall("evm_setNextBlockTimestamp", slot.Unix())
	f.rpcCall("evm_mine")
	block, err := f.client.BlockByNumber(ctx, nil)
	if err != nil || block.Time() != uint64(slot.Unix()) || len(block.Transactions()) != 2 {
		t.Fatalf("expected two fills in the single 12-second block: %v", err)
	}
	for i, tx := range block.Transactions() {
		from, err := types.Sender(types.LatestSignerForChainID(tx.ChainId()), tx)
		receipt, receiptErr := f.client.TransactionReceipt(ctx, tx.Hash())
		if err != nil || from != f.signer || tx.Nonce() != nonce+uint64(i) ||
			receiptErr != nil || receipt.Status != types.ReceiptStatusSuccessful || receipt.BlockHash != block.Hash() {
			t.Fatalf("fill %d did not confirm at its own nonce in block %s: %v %v", i, block.Hash(), err, receiptErr)
		}
	}
	if paid := f.balance(tOut, f.recipient); paid.Int64() != 180 {
		t.Fatalf("settled payout = %s, want 180", paid)
	}
	if engine.Spends.Finalized(first.OrderId) || engine.Spends.Finalized(second.OrderId) {
		t.Fatal("awards finalized without the configured confirmation depth")
	}
	f.rpcCall("evm_setNextBlockTimestamp", slot.Unix()+12)
	f.rpcCall("evm_mine")
	waitAwards(t, time.Now().Add(8*time.Second), func() bool {
		return engine.Spends.Finalized(first.OrderId) && engine.Spends.Finalized(second.OrderId)
	})
	t.Logf("both awards paid in block %d with consecutive nonces %d and %d", block.NumberU64(), nonce, nonce+1)
}

func waitAwards(t *testing.T, until time.Time, ready func() bool) {
	t.Helper()
	for time.Now().Before(until) {
		if ready() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("timed out waiting for both awards")
}
