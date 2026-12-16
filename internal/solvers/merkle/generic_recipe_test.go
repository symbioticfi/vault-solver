package merkle

import (
	"bytes"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/go-errors/errors"
	"github.com/go-logr/logr"
	accountbinding "github.com/symbioticfi/merkle-executor/sdk/bindings/merkleaccount"
	executorbinding "github.com/symbioticfi/merkle-executor/sdk/bindings/recipeexecutor"
	"github.com/symbioticfi/merkle-executor/sdk/keeper"
	"github.com/symbioticfi/merkle-executor/sdk/protocolio"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
	txmanager "github.com/symbioticfi/merkle-executor/sdk/transaction"
	"github.com/symbioticfi/vault-solver/api/bindings/multicall3"
	"github.com/symbioticfi/vault-solver/internal/chain"
	"github.com/symbioticfi/vault-solver/internal/solver"
	"github.com/symbioticfi/vault-solver/internal/testutil"
)

func TestFactoryPlannerUsesRecipeReadinessIndependentlyOfRequestID(t *testing.T) {
	for _, tc := range []struct {
		name, simulation    string
		ready, requestID    uint64
		wantIdle, wantError bool
	}{
		{name: "ready", ready: 1, requestID: 7},
		{name: "unused payable permission", ready: 1, requestID: 7, simulation: "payable metadata"},
		{name: "waiting", requestID: 7, wantIdle: true},
		{name: "zero request ID remains executable", ready: 1},
		{name: "zero request ID with closed gate waits", wantIdle: true},
		{name: "malformed result remains an error", simulation: "malformed", wantError: true},
		{name: "failed simulation remains an error", simulation: "revert", wantError: true},
		{name: "failed recipe check remains an error", simulation: "check failed", wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host := newGenericRecipeHost(t, tc.ready, tc.requestID, tc.simulation)
			execution, err := host.solver.keeper.Planner.PrepareExecution(t.Context(), host.solver.keeper.Strategies)
			if tc.wantIdle {
				if !errors.Is(err, provider.ErrNotReady) {
					t.Fatalf("closed recipe gate must wait after successful simulation: %v", err)
				}
			} else if tc.wantError {
				if err == nil || errors.Is(err, provider.ErrNotReady) {
					t.Fatalf("invalid execution was accepted or hidden as idle: %v", err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				plan := execution.Members[0].Plan
				targets, err := recipes.ManagedTargets(plan.Calldata)
				if err != nil || len(targets) != 1 || targets["2:0"] != common.HexToAddress("0x80") {
					t.Fatalf("host lost the unknown authorized action: %v, %v", targets, err)
				}
			}
			if host.simulations.Load()+host.batchProbes.Load() == 0 {
				t.Fatal("readiness bypassed execution of the original runtime")
			}
			if !tc.wantIdle && !tc.wantError && host.simulations.Load() == 0 {
				t.Fatal("admission bypassed the exact original executor simulation")
			}
		})
	}
}

func TestFactoryPlannerRebuildsUnsignedRecipeAgainstCurrentState(t *testing.T) {
	host := newGenericRecipeHost(t, 1, 0, "")
	planner := host.solver.keeper.Planner.(*keeper.Planner)
	_, err := planner.PrepareExecution(t.Context(), host.solver.keeper.Strategies)
	if err != nil {
		t.Fatal(err)
	}
	before := host.simulations.Load() + host.batchProbes.Load()
	host.ready.Store(0)
	if _, err := planner.PrepareExecution(t.Context(), host.solver.keeper.Strategies); !errors.Is(err, provider.ErrNotReady) {
		t.Fatalf("unsigned admission accepted a recipe whose gate closed: %v", err)
	}
	if host.simulations.Load()+host.batchProbes.Load() <= before {
		t.Fatal("unsigned readiness recheck skipped the original runtime")
	}
}

func TestFactoryPlannerUsesSDKAutomaticBatching(t *testing.T) {
	host := newGenericRecipeHost(t, 2, 7, "")
	execution, err := host.solver.keeper.Planner.PrepareExecution(t.Context(), host.solver.keeper.Strategies)
	if err != nil {
		t.Fatal(err)
	}
	plan := execution.Members[0].Plan
	binding := executorbinding.NewRecipeExecutor().GetABI()
	method := binding.Methods["multicall"]
	if len(plan.Calldata) < 4 || !bytes.Equal(plan.Calldata[:4], method.ID) {
		t.Fatal("host did not use the SDK batch")
	}
	args, err := method.Inputs.Unpack(plan.Calldata[4:])
	if err != nil {
		t.Fatal(err)
	}
	calls := args[0].([][]byte)
	if len(calls) != 2 || !bytes.Equal(calls[0], calls[1]) || host.batchProbes.Load() == 0 {
		t.Fatal("host must preserve both original executions and probe stateful progress")
	}
	before := host.simulations.Load()
	to, data, err := execution.Transaction()
	if err != nil || to != plan.Snapshot.Executor || !bytes.Equal(data, plan.Calldata) || host.simulations.Load() != before {
		t.Fatal("prepared transaction was changed or simulated again", err)
	}
}

type genericRecipeHost struct {
	solver             *Solver
	ready, simulations atomic.Uint64
	batchProbes        atomic.Uint64
}

func newGenericRecipeHost(t *testing.T, ready, requestID uint64, simulation string) *genericRecipeHost {
	t.Helper()
	return newRecipeHost(t, ready, requestID, simulation, nil)
}

type recipeHostFixture struct {
	recipe           recipes.Recipe
	tree             *recipes.Tree
	adapter, account common.Address
	results          func(uint64) []*big.Int
}

func newRecipeHost(t *testing.T, ready, requestID uint64, simulation string, fixture *recipeHostFixture) *genericRecipeHost {
	t.Helper()
	host := &genericRecipeHost{}
	host.ready.Store(ready)
	adapter := common.HexToAddress("0x100")
	executor, account, caller := common.HexToAddress("0x10"), common.HexToAddress("0x20"), common.HexToAddress("0x30")
	header := &types.Header{Number: big.NewInt(12), Difficulty: new(big.Int), GasLimit: 30_000_000}
	recipe, leaf := genericManagedRecipe(t)
	if fixture != nil {
		recipe, account, adapter = fixture.recipe, fixture.account, fixture.adapter
	}
	recipeHash, err := recipes.HashRecipe(recipe)
	if err != nil {
		t.Fatal(err)
	}
	root := leaf.Hash
	leaves := []any{map[string]any{"hash": leaf.Hash.Hex(), "target": leaf.Target.Hex(), "value": "0", "data": hexutil.Encode(leaf.Data), "dataMask": hexutil.Encode(leaf.DataMask), "proof": []string{}}}
	hashes := []common.Hash{leaf.Hash}
	if fixture != nil {
		root = fixture.tree.Root
		leaves, hashes = nil, nil
		for _, leaf := range fixture.tree.Leaves {
			leaves = append(leaves, map[string]any{"hash": leaf.Hash.Hex(), "target": leaf.Target.Hex(), "value": "0", "data": hexutil.Encode(leaf.Data), "dataMask": hexutil.Encode(leaf.DataMask), "proof": leaf.Proof})
			hashes = append(hashes, leaf.Hash)
		}
	}
	resultsFor := func(remaining uint64) []*big.Int {
		if fixture != nil {
			return fixture.results(remaining)
		}
		return []*big.Int{new(big.Int).SetUint64(remaining), new(big.Int).SetUint64(requestID), new(big.Int)}
	}
	if simulation == "payable metadata" {
		payable := leaf
		payable.Value = big.NewInt(1)
		payable.Hash, err = recipes.HashLeaf(payable)
		if err != nil {
			t.Fatal(err)
		}
		first, second := leaf.Hash, payable.Hash
		if first.Cmp(second) > 0 {
			first, second = second, first
		}
		root = crypto.Keccak256Hash(first[:], second[:])
		leaves[0].(map[string]any)["proof"] = []string{payable.Hash.Hex()}
		leaves = append(leaves, map[string]any{"hash": payable.Hash.Hex(), "target": payable.Target.Hex(), "value": "nonzero", "data": hexutil.Encode(payable.Data), "dataMask": hexutil.Encode(payable.DataMask), "proof": []string{leaf.Hash.Hex()}})
		hashes = append(hashes, payable.Hash)
	}
	curator := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/merkle/"+strings.ToLower(adapter.Hex())+"/"+root.Hex() || r.URL.RawQuery != "" {
			t.Error("host requested another permission artifact")
		}
		metadata := map[string]any{"chainId": 1, "adapter": adapter.Hex(), "root": root.Hex(), "account": account.Hex(), "leaves": leaves}
		testutil.WriteJSON(t, w, map[string]any{"bundle": map[string]any{"chainId": 1, "adapter": adapter.Hex(), "account": account.Hex(), "root": root.Hex(), "leaves": hashes, "metadata": metadata}})
	}))
	t.Cleanup(curator.Close)
	binding := executorbinding.NewRecipeExecutor()
	executorABI := binding.GetABI()
	byteArray, err := abi.NewType("bytes[]", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	byteType, err := abi.NewType("bytes", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	probeArgs := abi.Arguments{{Type: byteType}, {Type: byteArray}}
	probeOutput := abi.Arguments{{Type: byteArray}}
	var contractCall func(common.Address, []byte) []byte
	contractCall = func(target common.Address, data []byte) []byte {
		if target == common.HexToAddress(protocolio.StandardMulticall3) {
			method := multicall3.NewMulticall3().GetABI().Methods["aggregate3"]
			args, unpackErr := method.Inputs.Unpack(data[4:])
			if unpackErr != nil {
				t.Error(unpackErr)
				return nil
			}
			calls := *abi.ConvertType(args[0], new([]multicall3.Multicall3Call3)).(*[]multicall3.Multicall3Call3)
			results := make([]multicall3.Multicall3Result, len(calls))
			for i, call := range calls {
				results[i] = multicall3.Multicall3Result{Success: true, ReturnData: contractCall(call.Target, call.CallData)}
			}
			return genericPack(t, method.Outputs, results)
		}
		if target == account {
			accountABI := accountbinding.NewMerkleAccount().GetABI()
			method, methodErr := accountABI.MethodById(data)
			if methodErr != nil {
				t.Error(methodErr)
				return nil
			}
			if method.Name == "adapter" {
				return genericPack(t, method.Outputs, adapter)
			}
			if method.Name == "hasRole" {
				return genericPack(t, method.Outputs, true)
			}
			return genericPack(t, method.Outputs, root)
		}
		method, methodErr := executorABI.MethodById(data)
		if methodErr != nil || target != executor {
			t.Error("unexpected contract call", methodErr)
			return nil
		}
		switch method.Name {
		case "account":
			return genericPack(t, method.Outputs, account)
		case "caller":
			return genericPack(t, method.Outputs, caller)
		case "recipeHash":
			return genericPack(t, method.Outputs, recipeHash)
		case "recipeBlock":
			return genericPack(t, method.Outputs, big.NewInt(12))
		case "execute":
			host.simulations.Add(1)
			if simulation == "malformed" {
				return []byte{1}
			}
			return genericPack(t, method.Outputs, resultsFor(host.ready.Load()))
		case "multicall":
			return nil
		default:
			t.Error("unexpected executor method", method.Name)
			return nil
		}
	}
	rpcServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw json.RawMessage
		if decodeErr := json.NewDecoder(r.Body).Decode(&raw); decodeErr != nil {
			t.Error(decodeErr)
			return
		}
		var requests []plannerRPCRequest
		batch := raw[0] == '['
		if batch {
			_ = json.Unmarshal(raw, &requests)
		} else {
			requests = make([]plannerRPCRequest, 1)
			_ = json.Unmarshal(raw, &requests[0])
		}
		results := make([]any, len(requests))
		for i, request := range requests {
			response := map[string]any{"jsonrpc": "2.0", "id": request.ID}
			switch request.Method {
			case "eth_chainId":
				response["result"] = "0x1"
			case "eth_getBlockByNumber":
				response["result"] = header
			case "eth_getLogs":
				assertRecipePublicationFilter(t, request.Params, executor)
				event := binding.GetABI().Events["SetRecipe"]
				data := genericPack(t, event.Inputs.NonIndexed(), recipe.Queries, recipe.Steps)
				response["result"] = []types.Log{{Address: executor, BlockNumber: 12, BlockHash: header.Hash(), Topics: []common.Hash{event.ID, recipeHash}, Data: data}}
			case "eth_getCode":
				if string(request.Params[0]) == `"`+caller.Hex()+`"` && string(request.Params[1]) == `"latest"` {
					response["result"] = "0x"
					break
				}
				if string(request.Params[0]) != `"`+executor.Hex()+`"` || string(request.Params[1]) != `"0xc"` {
					t.Error("runtime code read was not pinned to the executor")
				}
				response["result"] = "0x00"
			case "eth_call":
				var call struct {
					From  common.Address `json:"from"`
					To    common.Address `json:"to"`
					Input hexutil.Bytes  `json:"input"`
				}
				_ = json.Unmarshal(request.Params[0], &call)
				if string(request.Params[1]) != `"0xc"` && string(request.Params[1]) != `"latest"` || call.To == executor && len(call.Input) >= 4 && string(call.Input[:4]) == string(binding.GetABI().Methods["execute"].ID) && call.From != caller {
					t.Error("host lost the pinned block or shared caller")
				}
				if len(request.Params) == 3 {
					host.batchProbes.Add(1)
					if call.From != caller || call.To != executor || !bytes.Equal(call.Input[:4], crypto.Keccak256([]byte("simulate(bytes,bytes[])"))[:4]) {
						t.Error("batch probe changed the original caller or executor")
						return
					}
					args, err := probeArgs.Unpack(call.Input[4:])
					if err != nil {
						t.Error(err)
						return
					}
					calls := args[1].([][]byte)
					if simulation == "revert" || simulation == "check failed" {
						response["error"] = map[string]any{"code": 3, "message": "execution reverted", "data": "0x"}
						break
					}
					results := make([][]byte, len(calls))
					for i := range calls {
						if simulation == "malformed" {
							results[i] = []byte{1}
							continue
						}
						remaining := uint64(0)
						if host.ready.Load() > uint64(i) {
							remaining = host.ready.Load() - uint64(i)
						}
						results[i] = genericPack(t, executorABI.Methods["execute"].Outputs, resultsFor(remaining))
					}
					response["result"] = hexutil.Bytes(genericPack(t, probeOutput, results))
					break
				}
				response["result"] = hexutil.Bytes(contractCall(call.To, call.Input))
				if (simulation == "revert" || simulation == "check failed") && call.To == executor && len(call.Input) >= 4 && string(call.Input[:4]) == string(binding.GetABI().Methods["execute"].ID) {
					delete(response, "result")
					rpcError := map[string]any{"code": 3, "message": "execution reverted"}
					if simulation == "check failed" {
						rpcError["data"] = hexutil.Encode(executorbinding.RecipeExecutorCheckFailedErrorID().Bytes()[:4])
					}
					response["error"] = rpcError
				}
			default:
				t.Error("unexpected RPC method", request.Method)
			}
			results[i] = response
		}
		if batch {
			testutil.WriteJSON(t, w, results)
		} else {
			testutil.WriteJSON(t, w, results[0])
		}
	}))
	t.Cleanup(rpcServer.Close)
	client, err := chain.Dial(t.Context(), []string{rpcServer.URL}, "", protocolio.StandardMulticall3, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	owner := factorySigner{address: caller}
	manager, err := txmanager.New(client, owner, big.NewInt(1), txmanager.Config{}, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	raw := strings.Replace(validConfig, "http://127.0.0.1:1/api/v1", curator.URL+"/api/v1", 1)
	built, err := factory(configNode(t, raw), solver.Deps{Chain: client, Signer: owner, MerkleTxManager: func() (*txmanager.Manager, error) { return manager, nil }, Log: logr.Discard()})
	if err != nil {
		t.Fatal(err)
	}
	host.solver = built.(*Solver)
	return host
}

func genericManagedRecipe(t *testing.T) (recipes.Recipe, recipes.Leaf) {
	t.Helper()
	word, _ := abi.NewType("uint256", "", nil)
	address, _ := abi.NewType("address", "", nil)
	data, _ := abi.NewType("bytes", "", nil)
	words, _ := abi.NewType("uint256[]", "", nil)
	hashes, _ := abi.NewType("bytes32[]", "", nil)
	bindings, _ := abi.NewType("uint256[][]", "", nil)
	leaf := recipes.Leaf{Target: common.HexToAddress("0x80"), Value: new(big.Int), Data: make([]byte, 36), DataMask: make([]byte, 36)}
	copy(leaf.Data, []byte{0xde, 0xad, 0xbe, 0xef})
	for i := 4; i < len(leaf.DataMask); i++ {
		leaf.DataMask[i] = 0xff
	}
	var err error
	leaf.Hash, err = recipes.HashLeaf(leaf)
	if err != nil {
		t.Fatal(err)
	}
	queryArgs := abi.Arguments{{Type: address}, {Type: data}, {Type: words}, {Type: word}}
	queries := [][]byte{
		genericPack(t, queryArgs, leaf.Target, []byte{1, 2, 3, 4}, []*big.Int{}, new(big.Int)),
		genericPack(t, queryArgs, leaf.Target, []byte{5, 6, 7, 8}, []*big.Int{}, new(big.Int)),
	}
	gate := new(big.Int).Lsh(big.NewInt(int64(recipes.Result)), 216)
	request := new(big.Int).Or(new(big.Int).Set(gate), big.NewInt(1))
	requestBinding := new(big.Int).Or(new(big.Int).Lsh(big.NewInt(4), 224), request)
	return recipes.Recipe{Queries: queries, Steps: [][]byte{
		append([]byte{recipes.Read}, genericPack(t, abi.Arguments{{Type: word}}, new(big.Int))...),
		append([]byte{recipes.Read}, genericPack(t, abi.Arguments{{Type: word}}, big.NewInt(1))...),
		append([]byte{recipes.Manage}, genericPack(t, abi.Arguments{{Type: word}, {Type: hashes}, {Type: bindings}}, gate, [][32]byte{leaf.Hash}, [][]*big.Int{{requestBinding}})...),
	}}, leaf
}

func genericPack(t *testing.T, args abi.Arguments, values ...any) []byte {
	t.Helper()
	data, err := args.Pack(values...)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
