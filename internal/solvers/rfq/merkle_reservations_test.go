package rfq

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/go-errors/errors"
	"github.com/go-logr/logr"
	"github.com/symbioticfi/merkle-executor/sdk/bindings/merkleaccount"
	"github.com/symbioticfi/merkle-executor/sdk/bindings/recipeexecutor"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
	merkletransaction "github.com/symbioticfi/merkle-executor/sdk/transaction"
	"github.com/symbioticfi/vault-solver/api/bindings/liquidlane/connector"
	"github.com/symbioticfi/vault-solver/api/bindings/multicall3"
	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/chain"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	connectorledger "github.com/symbioticfi/vault-solver/internal/liquidlane/connector"
	"github.com/symbioticfi/vault-solver/internal/signer"
	"github.com/symbioticfi/vault-solver/internal/solver"
	merklerfq "github.com/symbioticfi/vault-solver/internal/solvers/merkle/rfq"
	"github.com/symbioticfi/vault-solver/internal/txmanager"
	"gopkg.in/yaml.v3"
)

// Exercise factory route publication, account authentication and quote allocation.
func TestFactoryQuotesAuthenticateMerkleRouteWhileTransactionPending(t *testing.T) {
	rpcServer := rpc.NewServer()
	routeRPC := newMerkleQuoteRPC(t)
	if err := rpcServer.RegisterName("eth", routeRPC); err != nil {
		t.Fatal(err)
	}
	defer rpcServer.Stop()
	httpServer := httptest.NewServer(rpcServer)
	defer httpServer.Close()
	client, err := chain.Dial(t.Context(), []string{httpServer.URL}, "", common.HexToAddress("0x66").Hex(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	signing, err := signer.NewFromHexKey(strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	routeRPC.keeper = signing.Address()
	manager := txmanager.New(client, signing, big.NewInt(1), txmanager.Config{}, logr.Discard())
	if err := manager.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	curator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/orders" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"orders":[]}`))
			return
		}
		routeRPC.serveTree(w, r)
	}))
	defer curator.Close()
	t.Setenv("RFQ_BACKEND_SHARED_SECRET", "test-secret")
	text := strings.Replace(minimalConfig, "https://rfq-backend.example", curator.URL, 1) +
		"recipeExecutors: ['0x0000000000000000000000000000000000000043']\ncurator: {url: " + curator.URL + "}\n"
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(text), &node); err != nil {
		t.Fatal(err)
	}
	merkleManager, err := merkletransaction.New(pendingQuoteChain{client}, signing, big.NewInt(1), merkletransaction.Config{MaxFeeGwei: 100, ShutdownTimeout: time.Millisecond}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	if err := merkleManager.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	built, err := factory(*node.Content[0], solver.Deps{Chain: client, Signer: signing, TxManager: manager, MerkleTxManager: func() (*merkletransaction.Manager, error) { return merkleManager, nil }, Log: logr.Discard()})
	if err != nil {
		t.Fatal(err)
	}
	s := built.(*Solver)
	body := validQuoteBody()
	body.Amount = "456000000000000"
	id := "0x" + strings.Repeat("ab", 32)
	body.Adapters[0].DiscountID = &id
	body.Adapters[0].DiscountPrecision = "100000000"
	// A shared backend response also lists native adapters for other solvers.
	body.Adapters = append(body.Adapters, quoteAdapter{DiscountPrecision: "1000000", Adapter: common.HexToAddress("0xbad").Hex(), Asset: tOut.Hex(), BlockNumber: "1", MaxAssets: "1000", Discount: "0"})
	// Quotes decline until the verified routes are published.
	if decision, err := s.server.quotes.quote(t.Context(), &body); err != nil || decision.response != nil {
		t.Fatalf("quote before route publication = %+v %v", decision, err)
	}
	if err := s.merkle.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if response := do(t, s.server.handler(), http.MethodPost, "/quote", "test-secret", body); response.Code != http.StatusNoContent {
		t.Fatalf("quote before first successful award poll = %d, want 204", response.Code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	execDone := make(chan error, 1)
	go func() { defer close(done); merkleManager.Start(ctx) }()
	go func() { execDone <- s.runExecution(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		<-execDone
	})
	for deadline := time.Now().Add(time.Second); !s.server.quotes.canQuote(); {
		if time.Now().After(deadline) {
			t.Fatal("quotes stayed unavailable after a successful award poll")
		}
		time.Sleep(time.Millisecond)
	}
	sender := merkleManager.Sender("rfq-merkle")
	if err := sender.Submit(t.Context(), merkletransaction.ExecutionRequest{To: common.HexToAddress("0x10")}); err != nil {
		t.Fatal(err)
	}
	if !sender.Busy() || merkleManager.Available() {
		t.Fatal("fixture must retain an unresolved signed transaction")
	}
	for _, tc := range []struct {
		block, capacity string
		quoted          bool
	}{
		{"7", "456", true},
		{"999", "456", true},
		{"7", "900", true},
		{"999", "900", true},
	} {
		body.Adapters[0].BlockNumber, body.Adapters[0].MaxAssets = tc.block, tc.capacity
		decision, err := s.server.quotes.quote(t.Context(), &body)
		if err != nil || (decision.response != nil) != tc.quoted {
			t.Fatalf("block=%s quote=%+v err=%v", tc.block, decision, err)
		}
		status := http.StatusNoContent
		if tc.quoted {
			status = http.StatusOK
		}
		if response := do(t, s.server.handler(), http.MethodPost, "/quote", "test-secret", body); response.Code != status {
			t.Fatalf("pending quote HTTP status = %d, want %d: %s", response.Code, status, response.Body.String())
		}
	}

	tiered := body
	tiered.Adapters = []quoteAdapter{body.Adapters[0], body.Adapters[0]}
	tiered.Adapters[0].MaxOracleValue = new("456")
	tiered.Adapters[1].MinOracleValue = new("456")
	tiered.Adapters[1].Discount = "50000000"
	tiered.Adapters[1].DiscountID = new(common.Hash{1}.Hex())
	for _, tc := range []struct{ input, payout string }{
		{"455000000000000", "455"},
		{"456000000000000", "228"},
	} {
		tiered.Amount = tc.input
		response := do(t, s.server.handler(), http.MethodPost, "/quote", "test-secret", tiered)
		var quoted quoteResponse
		if err := json.Unmarshal(response.Body.Bytes(), &quoted); err != nil || response.Code != http.StatusOK || quoted.AmountOut != tc.payout {
			t.Fatalf("tier quote for %s = status %d, body %s; want payout %s", tc.input, response.Code, response.Body, tc.payout)
		}
	}

	_, quoteAccount, quoteRouteFound := s.merkle.ResolveRoute(common.HexToAddress(body.Adapters[0].Adapter), common.HexToAddress(body.TokenIn), tOut)
	if !quoteRouteFound {
		t.Fatal("fixture quote route is missing")
	}
	capacity := liquidlane.NewCapacityID(1, quoteAccount, tOut)
	spend := connectorledger.Spend{Amounts: liquidlane.CapacityReservations{capacity: big.NewInt(1)}, Deadline: time.Now().Add(time.Minute).Unix()}
	if err := s.merkle.Spends.ReserveQueued("queued", spend); err != nil {
		t.Fatal(err)
	}
	body.Adapters[0].MaxAssets = "456"
	if response := do(t, s.server.handler(), http.MethodPost, "/quote", "test-secret", body); response.Code != http.StatusNoContent {
		t.Fatalf("quote used a queued award's reserved capacity: %d", response.Code)
	}
	body.Adapters[0].MaxAssets = "457"
	if response := do(t, s.server.handler(), http.MethodPost, "/quote", "test-secret", body); response.Code != http.StatusOK {
		t.Fatalf("quote could not use the unreserved remainder: %d", response.Code)
	}
	s.merkle.Spends.PruneQueued(nil)

	// Each independent account covers only part of the requested input.
	routes := s.server.quotes.resolveRoute
	s.server.quotes.resolveRoute = func(connector, rwa, asset common.Address, decimals int) (common.Address, common.Address, bool) {
		if connector == common.HexToAddress("0x44") {
			return common.HexToAddress("0x45"), common.HexToAddress("0x46"), true
		}
		return routes(connector, rwa, asset, decimals)
	}
	split := body
	split.Adapters = append([]quoteAdapter(nil), body.Adapters[:1]...)
	split.Adapters[0].MaxAssets = "300"
	other := split.Adapters[0]
	other.Adapter = common.HexToAddress("0x44").Hex()
	otherID := common.HexToHash("0xabcd").Hex()
	other.DiscountID = &otherID
	split.Adapters = append(split.Adapters, other)
	decision, err := s.server.quotes.quote(t.Context(), &split)
	if err != nil || decision.response == nil {
		t.Fatalf("independent connector capacities should cover a split quote: %+v %v", decision.response, err)
	}

	// The same two offers cannot multiply a shared funding account's capacity.
	s.server.quotes.resolveRoute = func(connector, rwa, asset common.Address, decimals int) (common.Address, common.Address, bool) {
		recipe, account, ok := routes(common.HexToAddress(split.Adapters[0].Adapter), rwa, asset, decimals)
		if connector == common.HexToAddress(other.Adapter) {
			recipe = common.HexToAddress("0x45")
		}
		return recipe, account, ok
	}
	decision, err = s.server.quotes.quote(t.Context(), &split)
	if err != nil || decision.response != nil {
		t.Fatalf("shared account cannot fund the split quote: %+v %v", decision.response, err)
	}

	// Quote-only uses the same recipe permissions without a signing dependency.
	// No discount-list scan is needed to identify the configured connector.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unexpected backend lookup", http.StatusServiceUnavailable)
	}))
	defer backend.Close()
	t.Setenv("internal", "")
	quoteText := strings.Replace(text, curator.URL, backend.URL, 1)
	quoteText = strings.Replace(quoteText, "backendSharedSecretEnv: RFQ_BACKEND_SHARED_SECRET", "backendSharedSecretEnv: internal", 1) + "quoteOnly: true\n"
	if err := yaml.Unmarshal([]byte(quoteText), &node); err != nil {
		t.Fatal(err)
	}
	quoted, err := factory(*node.Content[0], solver.Deps{Chain: client, Log: logr.Discard()})
	if err != nil {
		t.Fatal(err)
	}
	quoteOnly := quoted.(*Solver)
	if quoteOnly.RequiresTxManager() || quoteOnly.RequiresMerkleTxManager() {
		t.Fatal("quote-only initialized a fill sender")
	}
	if err := quoteOnly.merkle.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	if response := do(t, quoteOnly.server.handler(), http.MethodPost, "/quote", "", body); response.Code != http.StatusOK {
		t.Fatalf("quote-only recipe route = %d: %s", response.Code, response.Body.String())
	}
	body.TokenIn = common.HexToAddress("0xbad").Hex()
	if response := do(t, quoteOnly.server.handler(), http.MethodPost, "/quote", "", body); response.Code != http.StatusNoContent {
		t.Fatalf("quote-only accepted unpermitted RWA = %d: %s", response.Code, response.Body.String())
	}
}

// Only the submission RPCs are stubbed; route authentication still uses the real chain client.
type pendingQuoteChain struct{ *chain.Client }

func (pendingQuoteChain) HeaderByNumber(context.Context, *big.Int) (*types.Header, error) {
	return &types.Header{Number: big.NewInt(7), BaseFee: big.NewInt(1), GasLimit: 30_000_000}, nil
}
func (pendingQuoteChain) FeeHistory(context.Context, uint64, *big.Int, []float64) (*ethereum.FeeHistory, error) {
	return &ethereum.FeeHistory{Reward: [][]*big.Int{{big.NewInt(1)}}}, nil
}
func (pendingQuoteChain) EstimateGas(context.Context, ethereum.CallMsg) (uint64, error) {
	return 21_000, nil
}
func (pendingQuoteChain) TransactionSenderBalanceAt(context.Context, common.Address, *big.Int) (*big.Int, error) {
	return big.NewInt(1e18), nil
}
func (pendingQuoteChain) SendTransaction(context.Context, *types.Transaction) error { return nil }
func (pendingQuoteChain) TransactionReceipt(context.Context, common.Hash) (*types.Receipt, error) {
	return nil, ethereum.NotFound
}

type merkleQuoteRPC struct {
	connectorCapacityRPC

	keeper common.Address
	recipe recipes.Recipe
	hash   common.Hash
	leaf   recipes.Leaf
}

func newMerkleQuoteRPC(t *testing.T) *merkleQuoteRPC {
	t.Helper()
	uintType, err := abi.NewType("uint256", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	addressType, err := abi.NewType("address", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	hashType, err := abi.NewType("bytes32", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	swap := connector.NewLiquidLaneConnector().PackSwap(connector.ILiquidLaneConnectorDiscountSwap{
		Discount:         connector.ILiquidLaneConnectorDiscount{TokenToRedeem: tIn, Discount: new(big.Int), Nonce: new(big.Int), Deadline: new(big.Int)},
		ProtocolDeadline: new(big.Int),
	}, nil, common.HexToAddress("0x10"), new(big.Int))
	leaf := recipes.Leaf{Target: vlt, Value: new(big.Int), Data: swap, DataMask: make([]byte, len(swap))}
	leaf.Hash, err = recipes.HashLeaf(leaf)
	if err != nil {
		t.Fatal(err)
	}
	input := new(big.Int).Or(new(big.Int).Lsh(new(big.Int).SetUint64(uint64(recipes.Input)), 216), big.NewInt(1))
	data, err := (abi.Arguments{{Type: uintType}, {Type: addressType}, {Type: addressType}, {Type: hashType}}).Pack(input, tOut, vlt, leaf.Hash)
	if err != nil {
		t.Fatal(err)
	}
	recipe := recipes.Recipe{Steps: [][]byte{append([]byte{recipes.Approve}, data...)}}
	hashesType, err := abi.NewType("bytes32[]", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	bindingsType, err := abi.NewType("uint256[][]", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	managed, err := (abi.Arguments{{Type: uintType}, {Type: hashesType}, {Type: bindingsType}}).Pack(big.NewInt(1), [][32]byte{leaf.Hash}, [][]*big.Int{{}})
	if err != nil {
		t.Fatal(err)
	}
	recipe.Steps = append(recipe.Steps, append([]byte{recipes.Manage}, managed...))
	hash, err := recipes.HashRecipe(recipe)
	if err != nil {
		t.Fatal(err)
	}
	return &merkleQuoteRPC{recipe: recipe, hash: hash, leaf: leaf}
}

func (s *merkleQuoteRPC) Call(_ context.Context, args map[string]any, block string, _ *map[string]any) (hexutil.Bytes, error) {
	raw, _ := args["input"].(string)
	if raw == "" {
		raw, _ = args["data"].(string)
	}
	data, err := hexutil.Decode(raw)
	if err != nil {
		return nil, err
	}
	return s.read(common.HexToAddress(args["to"].(string)), data, block)
}

func (s *merkleQuoteRPC) read(to common.Address, data []byte, block string) ([]byte, error) {
	if block == "latest" && to == common.HexToAddress("0x66") {
		// The mandatory startup check reads the Executor separately from recipe identity.
		method := multicall3.NewMulticall3().GetABI().Methods["aggregate3"]
		values, err := method.Inputs.Unpack(data[4:])
		if err != nil {
			return nil, err
		}
		calls := *abi.ConvertType(values[0], new([]multicall3.Multicall3Call3)).(*[]multicall3.Multicall3Call3)
		if len(calls) < 4 || calls[0].Target != common.HexToAddress("0x10") || !bytes.HasPrefix(calls[0].CallData, executorABI.Methods["fillWithPermit"].ID) || !bytes.HasPrefix(calls[1].CallData, executorABI.Methods["fillWithPermitBytes"].ID) {
			return nil, errors.New("unexpected latest-block Executor verification")
		}
		results := make([]multicall3.Multicall3Result, len(calls))
		results[0].ReturnData = executor.ExecutorNotCallerErrorID().Bytes()[:4]
		results[1].ReturnData = executor.ExecutorNotCallerErrorID().Bytes()[:4]
		results[2] = multicall3.Multicall3Result{Success: true, ReturnData: common.LeftPadBytes([]byte{0x42}, 32)}
		results[3] = multicall3.Multicall3Result{Success: true, ReturnData: common.LeftPadBytes(s.keeper.Bytes(), 32)}
		return method.Outputs.Pack(results)
	}
	if block != "0x7" {
		return nil, errors.New("identity read escaped pinned block")
	}
	if to == common.HexToAddress("0x43") {
		contractABI := recipeexecutor.NewRecipeExecutor().GetABI()
		method, err := contractABI.MethodById(data)
		if err != nil {
			return nil, err
		}
		switch method.RawName {
		case "account":
			return method.Outputs.Pack(vlt)
		case "caller":
			return method.Outputs.Pack(common.HexToAddress("0x10"))
		case "recipeHash":
			return method.Outputs.Pack(s.hash)
		case "recipeBlock":
			return method.Outputs.Pack(big.NewInt(7))
		}
	}
	if to == vlt {
		if bytes.Equal(data, merkleaccount.NewMerkleAccount().PackRoot()) {
			return s.leaf.Hash.Bytes(), nil
		}
		if bytes.Equal(data, merkleaccount.NewMerkleAccount().PackAdapter()) {
			return common.LeftPadBytes(merkleQuoteAdapter.Bytes(), 32), nil
		}
		// Use generated connector selectors for the immutable identity.
		binding := connector.NewLiquidLaneConnector()
		if bytes.Equal(data, binding.PackAccount()) {
			return common.LeftPadBytes(vlt.Bytes(), 32), nil
		}
		if bytes.Equal(data, binding.PackOutputAsset()) {
			return common.LeftPadBytes(tOut.Bytes(), 32), nil
		}
	}
	contractABI := multicall3.NewMulticall3().GetABI()
	method, err := contractABI.MethodById(data)
	if err != nil {
		return nil, err
	}
	values, err := method.Inputs.Unpack(data[4:])
	if err != nil {
		return nil, err
	}
	calls := *abi.ConvertType(values[0], new([]multicall3.Multicall3Call3)).(*[]multicall3.Multicall3Call3)
	results := make([]multicall3.Multicall3Result, len(calls))
	for index, call := range calls {
		raw, err := s.read(call.Target, call.CallData, block)
		if err != nil {
			return nil, err
		}
		results[index] = multicall3.Multicall3Result{Success: true, ReturnData: raw}
	}
	return method.Outputs.Pack(results)
}

var merkleQuoteAdapter = common.HexToAddress("0xad")

// The swap leaf commits the RWA used for local recipe selection.
func (s *merkleQuoteRPC) serveTree(w http.ResponseWriter, _ *http.Request) {
	scope := `"chainId":"1","adapter":"` + strings.ToLower(merkleQuoteAdapter.Hex()) + `","account":"` + strings.ToLower(vlt.Hex()) + `","root":"` + s.leaf.Hash.Hex() + `"`
	leaf, err := json.Marshal(map[string]any{"hash": s.leaf.Hash.Hex(), "target": s.leaf.Target.Hex(), "value": "0", "data": hexutil.Encode(s.leaf.Data), "dataMask": hexutil.Encode(s.leaf.DataMask), "proof": []string{}})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"bundle":{` + scope + `,"leaves":["` + s.leaf.Hash.Hex() + `"],"metadata":{` + scope + `,"leaves":[` + string(leaf) + `]}}}`))
}

func (s *merkleQuoteRPC) GetLogs(context.Context, map[string]any) ([]types.Log, error) {
	event := recipeexecutor.NewRecipeExecutor().GetABI().Events["SetRecipe"]
	data, err := event.Inputs.NonIndexed().Pack(s.recipe.Queries, s.recipe.Steps)
	if err != nil {
		return nil, err
	}
	header := &types.Header{Number: big.NewInt(7), Difficulty: big.NewInt(1)}
	return []types.Log{{Address: common.HexToAddress("0x43"), Topics: []common.Hash{event.ID, s.hash}, Data: data, BlockNumber: 7, BlockHash: header.Hash()}}, nil
}

func (*merkleQuoteRPC) GetTransactionCount(context.Context, common.Address, string) (hexutil.Uint64, error) {
	return 0, nil
}

func TestRFQTransactionManagerFollowsExecutionMode(t *testing.T) {
	native := &Solver{}
	if !native.RequiresTxManager() || native.RequiresMerkleTxManager() {
		t.Fatal("native RFQ must retain the existing transaction manager")
	}
	merkle := &Solver{cfg: &Config{}, merkle: &merklerfq.Solver{}}
	if merkle.RequiresTxManager() || !merkle.RequiresMerkleTxManager() {
		t.Fatal("Merkle RFQ must use only the SDK transaction manager")
	}
}

func TestNativeFactoryDoesNotConfigureMerkleTransactions(t *testing.T) {
	rpcServer := rpc.NewServer()
	if err := rpcServer.RegisterName("eth", newMerkleQuoteRPC(t)); err != nil {
		t.Fatal(err)
	}
	defer rpcServer.Stop()
	httpServer := httptest.NewServer(rpcServer)
	defer httpServer.Close()
	client, err := chain.Dial(t.Context(), []string{httpServer.URL}, "", common.HexToAddress("0x66").Hex(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	signing, err := signer.NewFromHexKey(strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	// The native engine accepts confirmation depths beyond the SDK's bound.
	manager := txmanager.New(client, signing, big.NewInt(1), txmanager.Config{Confirmations: 1025}, logr.Discard())
	t.Setenv("RFQ_BACKEND_SHARED_SECRET", "test-secret")
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(minimalConfig+oneAdapter+"solverMode: internal\n"), &node); err != nil {
		t.Fatal(err)
	}
	calls := 0
	built, err := factory(*node.Content[0], solver.Deps{
		Chain: client, Signer: signing, TxManager: manager, Log: logr.Discard(),
		MerkleTxManager: func() (*merkletransaction.Manager, error) {
			calls++
			return merkletransaction.New(client, signing, big.NewInt(1), merkletransaction.Config{MaxFeeGwei: 100, Confirmations: 1025}, logr.Discard())
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 0 || !solver.RequiresTxManager(built) || solver.RequiresMerkleTxManager(built) {
		t.Fatal("native RFQ configured the Merkle transaction manager")
	}
	if rr := do(t, built.(*Solver).server.handler(), http.MethodPost, "/quote", "", validQuoteBody()); rr.Code != http.StatusForbidden {
		t.Fatalf("internal solver mode with a configured secret returned %d, want 403", rr.Code)
	}
}
