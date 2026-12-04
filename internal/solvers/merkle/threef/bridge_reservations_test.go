package threef

import (
	"context"
	"encoding/json"
	"math/big"
	"path/filepath"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/symbioticfi/merkle-executor/sdk/keeper"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
)

func TestBridgeReservationsProtectTheirRequest(t *testing.T) {
	a, b, other := common.HexToAddress("0xa"), common.HexToAddress("0xb"), common.HexToAddress("0xc")
	ledger := remoteCash{Manager: big.NewInt(741), Transit: big.NewInt(50)}
	reserved := bridgeBalances{}
	reserved.add(a, big.NewInt(741), true)
	reserved.add(b, big.NewInt(50), false)
	mint := reserved.mintCash(ledger.Manager)
	if mint.available(other).Sign() != 0 || mint.available(b).Sign() != 0 || mint.available(a).Int64() != 741 {
		t.Fatalf("unrelated mint can spend protected cash, or owner cannot spend: %+v", mint)
	}
	mint.spend(a, big.NewInt(741))
	if mint.available(other).Sign() != 0 || mint.available(a).Sign() != 0 {
		t.Fatal("minting the owner did not debit the planned balance")
	}
}

func TestBridgeAllocationsSplitOnlyActualShortfall(t *testing.T) {
	a, b, c := common.HexToAddress("0xa"), common.HexToAddress("0xb"), common.HexToAddress("0xc")
	deadline := time.Unix(1000, 0)
	wins := []chainWin{{Request: a, Deadline: deadline, Principal: big.NewInt(120)}, {Request: b, Deadline: deadline, Principal: big.NewInt(80)}, {Request: c, Deadline: deadline, Principal: big.NewInt(90)}}
	cash := remoteCash{Manager: big.NewInt(90), Transit: big.NewInt(110)}
	reserved := bridgeBalances{}
	reserved.add(a, big.NewInt(90), true)
	reserved.add(b, big.NewInt(80), false)
	// Thirty in transit is free to cover A. C needs ninety, but only forty can be burned now.
	next, total := reserved.allocate(cash, wins, big.NewInt(40), 10)
	if len(next) != 1 || next[0].Request != c || next[0].Amount.Int64() != 40 || total.Int64() != 40 {
		t.Fatalf("allocations = %+v, amount = %s", next, total)
	}
}

func TestBridgeBookRestoresSignedBatch(t *testing.T) {
	name := filepath.Join(t.TempDir(), "reservations.json")
	owner := bridgeBookOwner{SourceChain: "1", Account: common.HexToAddress("0xa"), Signer: common.HexToAddress("0xb")}
	book, err := openBridgeBook(name, owner)
	if err != nil {
		t.Fatal(err)
	}
	member := bridgeBatch{Route: bridgeRoute{Chain: 8453}, SourceBlock: 7, Allocations: []bridgeAllocation{
		{Request: common.HexToAddress("0xc"), Deadline: time.Unix(1000, 0), Amount: big.NewInt(41), AuthBlock: 20},
		{Request: common.HexToAddress("0xd"), Deadline: time.Unix(1010, 0), Amount: big.NewInt(30), AuthBlock: 21},
	}}
	to := common.HexToAddress("0xe")
	plan := testReservedBridgePlan(t, to, owner, member.Allocations)
	planner := &mintPlanning{bridgeBook: book, fundRoutes: map[common.Address]bridgeRoute{to: member.Route}}
	if err := planner.stageBridgePlan(plan); err != nil {
		t.Fatal(err)
	}
	if len(book.snapshot()) != 0 {
		t.Fatal("an unsigned plan created a durable reservation")
	}
	target, data, err := plan.Transaction()
	if err != nil {
		t.Fatal(err)
	}
	tx := types.NewTx(&types.DynamicFeeTx{To: &target, Nonce: 12, Data: data, GasFeeCap: big.NewInt(1)})
	replacement := types.NewTx(&types.DynamicFeeTx{To: &target, Nonce: 12, Data: data, GasFeeCap: big.NewInt(2)})
	if err := book.signed(tx); err != nil {
		t.Fatal(err)
	}
	book.clearPlans()
	if err := book.signed(replacement); err != nil {
		t.Fatal(err)
	}
	if err := book.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := openBridgeBook(name, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	attempts := restarted.snapshot()
	if len(attempts) != 1 || len(attempts[0].Hashes) != 2 || attempts[0].Hashes[1] != replacement.Hash() || len(attempts[0].Batches[0].Allocations) != 2 {
		t.Fatalf("restart lost batched reservations or replacement: %+v", attempts)
	}
}

func TestBridgeReservationsFollowBurnAndReleaseAfterRestart(t *testing.T) {
	f := newRuntimeFixture(t)
	remote, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	first, second, unreservedRequest := common.HexToAddress("0xa"), common.HexToAddress("0xb"), common.HexToAddress("0xc")
	firstAuthorized, secondAuthorized := uint64(700_000_000), uint64(49_291_445)
	f.ethereum.block, f.remote.block = big.NewInt(200), big.NewInt(9000)
	f.remote.on(first, requestABI.PackMintAuthorization(realManager), func(ethereum.CallMsg) ([]byte, error) {
		return append(word(firstAuthorized), word(0)...), nil
	})
	f.remote.on(second, requestABI.PackMintAuthorization(realManager), func(ethereum.CallMsg) ([]byte, error) {
		return append(word(secondAuthorized), word(0)...), nil
	})
	f.remote.on(runtimeAsset, tokenABI.PackBalanceOf(realManager), func(ethereum.CallMsg) ([]byte, error) {
		return word(f.used * 749_291_445), nil
	})
	path := filepath.Join(t.TempDir(), "reservations.json")
	owner := bridgeBookOwner{SourceChain: "1", Account: runtimeAccount, Signer: common.HexToAddress("0xd")}
	book, err := openBridgeBook(path, owner)
	if err != nil {
		t.Fatal(err)
	}
	to := common.HexToAddress("0xe")
	tx := types.NewTx(&types.DynamicFeeTx{To: &to, Nonce: 12, Data: []byte{1}})
	deadline := providerNow.Add(time.Hour)
	// The recorded anchor still finds this burn even outside the configured scan window.
	book.stage(to, tx.Data(), []bridgeBatch{{Route: remote.bridgeRoute(), SourceBlock: 89, Allocations: []bridgeAllocation{
		{Request: first, Deadline: deadline, Amount: big.NewInt(700_000_000), AuthBlock: 9000},
		{Request: second, Deadline: deadline, Amount: big.NewInt(49_291_445), AuthBlock: 9000},
	}}})
	if err := book.signed(tx); err != nil {
		t.Fatal(err)
	}
	burned := burnLog(t, 90, runtimeAccount, realManager, 6, 749_291_445)
	burned.TxHash = tx.Hash()
	f.ethereum.logs = []types.Log{burned}
	remote.bridgeBook = book
	cash, _, err := remote.observe(t.Context())
	if err != nil || cash.bridges.transit[first].Int64() != 700_000_000 || cash.bridges.transit[second].Int64() != 49_291_445 {
		t.Fatalf("in-transit reservations = %+v, err = %v", cash.bridges, err)
	}
	if err := book.Close(); err != nil {
		t.Fatal(err)
	}
	remote.bridgeBook, err = openBridgeBook(path, owner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = remote.bridgeBook.Close() })
	remote.scanned = 0
	remote.transit = newTransit(realManager, 0, 6)
	f.api.messages[tx.Hash()] = []attestedMessage{{Message: common.FromHex(realMessage), Attestation: []byte{1}, Complete: true}}
	f.used = 1
	cash, _, err = remote.observe(t.Context())
	if err != nil || cash.Transit.Sign() != 0 || cash.bridges.mintCash(cash.Manager).available(unreservedRequest).Sign() != 0 {
		t.Fatalf("landed cash escaped reservations after restart: cash = %+v, err = %v", cash, err)
	}
	if got := cash.bridges.unlisted(map[common.Address]*big.Int{first: big.NewInt(700_000_000)}); got.Int64() != 49_291_445 {
		t.Fatalf("unlisted commitment = %s", got)
	}
	firstAuthorized = 0
	cash, _, err = remote.observe(t.Context())
	if err != nil || cash.bridges.landed[first] != nil || cash.bridges.landed[second].Int64() != 49_291_445 {
		t.Fatalf("confirmed revocation did not release just the first request: cash = %+v, err = %v", cash, err)
	}
	if remaining := remote.bridgeBook.snapshot(); len(remaining) != 1 || len(remaining[0].Batches[0].Allocations) != 1 {
		t.Fatalf("release was not journaled: %+v", remaining)
	}
}

func TestReservationReleaseRequiresConfirmedAuthorizationOrDeadline(t *testing.T) {
	request, maker := common.HexToAddress("0xa"), common.HexToAddress("0xb")
	for _, tc := range []struct {
		name      string
		block     uint64
		timestamp uint64
		principal uint64
		readError bool
		release   bool
	}{
		{name: "authorization not yet confirmed", block: 19, timestamp: 998},
		{name: "still authorized", block: 20, timestamp: 999, principal: 1},
		{name: "confirmed zero", block: 21, timestamp: 999, release: true},
		{name: "confirmed expiry", block: 21, timestamp: 1000, principal: 1, release: true},
		{name: "RPC failure keeps protection", block: 21, timestamp: 999, readError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			header := &types.Header{Number: new(big.Int).SetUint64(tc.block), Time: tc.timestamp}
			f := &fakeChain{t: t, block: header.Number}
			f.on(request, requestABI.PackMintAuthorization(maker), func(ethereum.CallMsg) ([]byte, error) {
				if tc.readError {
					return nil, ethereum.NotFound
				}
				return append(word(tc.principal), word(0)...), nil
			})
			chain := &remoteChain{manager: maker, client: f}
			a := bridgeAllocation{Request: request, Deadline: time.Unix(1000, 0), AuthBlock: 20}
			got, err := chain.reservationReleased(t.Context(), header, a, make(map[common.Address]bool))
			if got != tc.release || (err != nil) != tc.readError {
				t.Fatalf("release = %t, err = %v", got, err)
			}
		})
	}
}

func TestBridgeReservationsUseCanonicalFundingEvidence(t *testing.T) {
	f := newRuntimeFixture(t)
	remote, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	request := common.HexToAddress("0xa")
	f.ethereum.block, f.remote.block = big.NewInt(200), big.NewInt(9000)
	f.remote.on(request, requestABI.PackMintAuthorization(realManager), func(ethereum.CallMsg) ([]byte, error) {
		return append(word(800), word(0)...), nil
	})
	owner := bridgeBookOwner{SourceChain: "1", Account: runtimeAccount, Signer: common.HexToAddress("0xb")}
	book, err := openBridgeBook(filepath.Join(t.TempDir(), "reservations.json"), owner)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = book.Close() })
	remote.bridgeBook = book
	var finalizedNonce uint64
	remote.sourceNonce = func(_ context.Context, signer common.Address, block *big.Int) (uint64, error) {
		if signer != owner.Signer || block.Cmp(f.ethereum.block) != 0 {
			t.Fatalf("source nonce read at %v for %s", block, signer)
		}
		return finalizedNonce, nil
	}
	to := common.HexToAddress("0xe")
	tx := types.NewTx(&types.DynamicFeeTx{To: &to, Nonce: 12, Data: []byte{1}})
	book.stage(to, tx.Data(), []bridgeBatch{{Route: remote.bridgeRoute(), SourceBlock: 180, Allocations: []bridgeAllocation{
		{Request: request, Deadline: providerNow.Add(time.Hour), Amount: big.NewInt(800), AuthBlock: 9000},
	}}})
	if err := book.signed(tx); err != nil {
		t.Fatal(err)
	}
	cash, _, err := remote.observe(t.Context())
	if err != nil || cash.bridges.pending[request].Int64() != 800 || len(book.snapshot()) != 1 {
		t.Fatalf("ambiguous source attempt was dropped: cash = %+v, err = %v", cash, err)
	}
	if free := cash.bridges.mintCash(cash.Manager).available(common.HexToAddress("0xf")); free.Int64() != 200 {
		t.Fatalf("ambiguous funding became free cash: %s", free)
	}
	finalizedNonce = 13
	cash, _, err = remote.observe(t.Context())
	if err != nil || len(cash.bridges.pending) != 0 || len(book.snapshot()) != 0 {
		t.Fatalf("finalized nonce without a burn still counts as a reservation: cash = %+v, err = %v", cash, err)
	}
}

func testReservedBridgePlan(t *testing.T, executor common.Address, owner bridgeBookOwner, allocations []bridgeAllocation) keeper.ExecutionPlan {
	t.Helper()
	_, recipe, tree := loadFundRecipe(t)
	inputs := map[uint]string{0: "71"}
	calldata, _, err := recipes.Assemble(recipe, tree, inputs, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := json.Marshal(allocations)
	if err != nil {
		t.Fatal(err)
	}
	return keeper.ExecutionPlan{To: executor, Sender: owner.Signer, Members: []keeper.PlanMember{{
		Name: "fund",
		Plan: keeper.Plan{Snapshot: provider.Snapshot{Account: owner.Account, Caller: owner.Signer, Executor: executor, BlockNumber: big.NewInt(7)},
			Calldata: calldata, Outputs: [][]provider.Output{{{Inputs: inputs, Data: meta}}}},
	}}}
}
