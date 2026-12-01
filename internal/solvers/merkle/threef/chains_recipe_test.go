package threef

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"math/big"
	"os"
	"slices"
	"testing"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/bindings/accessmanager"
	accountbinding "github.com/symbioticfi/merkle-executor/sdk/bindings/merkleaccount"
	executorbinding "github.com/symbioticfi/merkle-executor/sdk/bindings/recipeexecutor"
	"github.com/symbioticfi/merkle-executor/sdk/keeper"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
)

const baseRecipePath = "testdata/base_recipe_mint.json"

// BaseChain.sol constants pinned into the mint leaf.
var (
	baseRecipePortal = common.HexToAddress("0x49048044D57e1C92A77f79988d21Fa8fAF74E97e")
	baseRecipeUSDC   = common.HexToAddress("0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913")
)

const baseRecipePortalGas = 1_000_000

type baseRecipeFixture struct {
	Account    common.Address  `json:"account"`
	Manager    common.Address  `json:"manager"`
	Policy     common.Address  `json:"policy"`
	Recipe     hexutil.Bytes   `json:"recipe"`
	RecipeHash common.Hash     `json:"recipeHash"`
	Bound      baseRecipeBound `json:"bound"`
}

// baseRecipeBound is BaseAliasPayloads.mintThreeF called with these values.
type baseRecipeBound struct {
	Request      common.Address `json:"request"`
	MaxPrincipal string         `json:"maxPrincipal"`
	MinYield     string         `json:"minYield"`
	Data         hexutil.Bytes  `json:"data"`
}

func (f baseRecipeFixture) inputs() baseRecipeInputs {
	return baseRecipeInputs{0: new(big.Int).SetBytes(f.Bound.Request[:]).String(), 1: f.Bound.MaxPrincipal, 2: f.Bound.MinYield}
}

func loadBaseRecipe(t *testing.T) (baseRecipeFixture, recipes.Recipe, *recipes.Tree) {
	t.Helper()
	raw, err := os.ReadFile(baseRecipePath)
	if err != nil {
		t.Fatal(err)
	}
	var fixture baseRecipeFixture
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	recipe, err := recipes.DecodeRecipe(fixture.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	if hash, err := recipes.HashRecipe(recipe); err != nil || hash != fixture.RecipeHash {
		t.Fatal("adapters recipe commitment changed", err)
	}
	tree, err := recipes.DecodeTree(raw)
	if err != nil {
		t.Fatal(err)
	}
	return fixture, recipe, tree
}

// baseRecipeInputs is the smallest provider the recipe needs: it owns the literal keeper inputs.
type baseRecipeInputs map[uint]string

func (p baseRecipeInputs) RecipeRequirements(provider.Snapshot, recipes.Recipe, *recipes.Tree) (keeper.RecipeRequirements, error) {
	return keeper.RecipeRequirements{Inputs: slices.Sorted(maps.Keys(p))}, nil
}

func (p baseRecipeInputs) PrepareRecipe(context.Context, provider.Snapshot, recipes.Recipe, *recipes.Tree, map[uint]*big.Int) ([]provider.Output, error) {
	return []provider.Output{{Inputs: p}}, nil
}

func baseRecipeSelector(signature string) []byte { return crypto.Keccak256([]byte(signature))[:4] }

func baseRecipeWord(value any) []byte {
	switch v := value.(type) {
	case common.Address:
		return common.LeftPadBytes(v[:], 32)
	case *big.Int:
		return v.FillBytes(make([]byte, 32))
	}
	panic("unsupported word")
}

// recipeTestChain is the Ethereum state the planner reads for one committed recipe: its SetRecipe
// log, the executor's identity, the account's root and roles, and an execute simulation that passes.
func recipeTestChain(t *testing.T, executor, caller, account common.Address, recipeHash common.Hash, recipe recipes.Recipe, tree *recipes.Tree, simulated *[]byte) offerTestChain {
	t.Helper()
	executorABI, accountABI := executorbinding.NewRecipeExecutor().GetABI(), accountbinding.NewMerkleAccount().GetABI()
	header := &types.Header{Number: big.NewInt(12), Time: 1000, Difficulty: new(big.Int), GasLimit: 30_000_000}
	event := executorABI.Events["SetRecipe"]
	published, err := event.Inputs.NonIndexed().Pack(recipe.Queries, recipe.Steps)
	if err != nil {
		t.Fatal(err)
	}
	chain := offerTestChain{header: header, logs: []types.Log{{Address: executor, BlockNumber: 12, BlockHash: header.Hash(), Topics: []common.Hash{event.ID, recipeHash}, Data: published}}}
	chain.readFunc = func(_ context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
		if block == nil || block.Cmp(header.Number) != 0 {
			return nil, errors.New("read lost the pinned block")
		}
		switch *msg.To {
		case executor:
			method, err := executorABI.MethodById(msg.Data)
			if err != nil {
				return nil, err
			}
			switch method.Name {
			case "account":
				return method.Outputs.Pack(account)
			case "caller":
				return method.Outputs.Pack(caller)
			case "recipeHash":
				return method.Outputs.Pack(recipeHash)
			case "recipeBlock":
				return method.Outputs.Pack(header.Number)
			case "execute":
				if msg.From != caller {
					return nil, errors.New("simulation lost the executor caller")
				}
				*simulated = bytes.Clone(msg.Data)
				// Passing checks and the manage step all return zero.
				results := make([]*big.Int, len(recipe.Steps))
				for i := range results {
					results[i] = new(big.Int)
				}
				return method.Outputs.Pack(results)
			}
		case account:
			method, err := accountABI.MethodById(msg.Data)
			if err != nil {
				return nil, err
			}
			switch method.Name {
			case "root":
				return method.Outputs.Pack(tree.Root)
			case "hasRole":
				return method.Outputs.Pack(true)
			}
		}
		return nil, errors.New("unexpected read")
	}
	return chain
}

func TestBaseRecipePlansThroughSDKPlanner(t *testing.T) {
	fixture, recipe, tree := loadBaseRecipe(t)
	executor, caller := common.HexToAddress("0x10"), common.HexToAddress("0x30")
	executorABI, accountABI := executorbinding.NewRecipeExecutor().GetABI(), accountbinding.NewMerkleAccount().GetABI()
	var simulated []byte
	chain := recipeTestChain(t, executor, caller, fixture.Account, fixture.RecipeHash, recipe, tree, &simulated)
	planner := &keeper.Planner{Chain: chain, ChainID: big.NewInt(1), Caller: caller}
	inputs := fixture.inputs()
	plan, err := planner.PrepareExecution(t.Context(), []keeper.Strategy{{
		Config:    keeper.Config{Name: "base-mint", Executor: executor.Hex(), Account: fixture.Account.Hex(), RecipeHash: fixture.RecipeHash.Hex(), Tree: baseRecipePath},
		Providers: []keeper.Provider{inputs},
	}})
	if err != nil {
		t.Fatalf("planner rejected the Base mint recipe: %v (failures: %v)", err, plan.Failures)
	}
	if len(plan.Members) != 1 {
		t.Fatalf("expected one planned member, got %d", len(plan.Members))
	}
	member := plan.Members[0].Plan
	if member.Recipe.RecipeHash != fixture.RecipeHash || member.Snapshot.Account != fixture.Account || !slices.Equal(member.Leaves, []common.Hash{tree.Root}) {
		t.Fatalf("planner changed recipe identity or permissions: %+v", member.Recipe)
	}
	to, data, err := plan.Transaction()
	if err != nil || to != executor || !bytes.Equal(data, member.Calldata) || !bytes.Equal(data, simulated) {
		t.Fatal("prepared transaction is not the simulated executor call", err)
	}
	method := executorABI.Methods["execute"]
	if !bytes.HasPrefix(data, method.ID) {
		t.Fatal("planner did not prepare a single execute call")
	}
	args, err := method.Inputs.Unpack(data[4:])
	if err != nil {
		t.Fatal(err)
	}
	sent := args[2].([]*big.Int)
	if len(sent) != len(inputs) {
		t.Fatalf("expected three keeper inputs, got %v", sent)
	}
	for i, value := range sent {
		if value.String() != inputs[uint(i)] {
			t.Fatalf("input %d is %s, want %s", i, value, inputs[uint(i)])
		}
	}
	runtime := args[3].([][]byte)
	if len(runtime) != 1 {
		t.Fatalf("expected one manage slot, got %d", len(runtime))
	}
	managed, err := accountABI.Methods["manage"].Inputs.Unpack(runtime[0])
	if err != nil {
		t.Fatal(err)
	}
	actions := *abi.ConvertType(managed[0], new([]accountbinding.IMerkleAccountAction)).(*[]accountbinding.IMerkleAccountAction)
	leaf := tree.Leaves[0]
	if len(actions) != 1 || actions[0].Target != baseRecipePortal || actions[0].Value.Sign() != 0 || !bytes.Equal(actions[0].Data, leaf.Data) || !bytes.Equal(actions[0].DataMask, leaf.DataMask) {
		t.Fatal("execute must carry the unbound portal template; the executor binds it on-chain")
	}
	// The portal calldata follows from the prepared call alone: template plus committed bindings plus inputs.
	committed, err := recipes.ManagedActions(recipe, tree)
	if err != nil {
		t.Fatal(err)
	}
	bound, err := bindAction(recipes.ManagedAction{Leaf: recipes.Leaf{Data: actions[0].Data}, Bindings: committed[0].Bindings}, sent)
	if err != nil || !bytes.Equal(bound, fixture.Bound.Data) {
		t.Fatal("prepared call does not bind to the portal calldata built by the adapters scripts", err)
	}
}

func TestBaseRecipeBoundPortalCalldata(t *testing.T) {
	fixture, recipe, tree := loadBaseRecipe(t)
	actions, err := recipes.ManagedActions(recipe, tree)
	if err != nil || len(actions) != 1 || actions[0].Key != "3:0" {
		t.Fatalf("expected the single mint action at step 3: %+v, %v", actions, err)
	}
	action := actions[0]
	// request, principal and yield in beginPushMint; approve spender and amount; execute target of
	// the mint; mint principal and yield; spender of the allowance reset.
	wantOffsets := []uint32{560, 592, 624, 848, 880, 1004, 1104, 1136, 1360}
	wantInputs := []uint64{0, 1, 2, 0, 1, 0, 1, 2, 0}
	if len(action.Bindings) != len(wantOffsets) {
		t.Fatalf("expected nine bindings, got %d", len(action.Bindings))
	}
	for i, binding := range action.Bindings {
		if binding.Offset != wantOffsets[i] || binding.Value.Source != recipes.Input || binding.Value.Value.Uint64() != wantInputs[i] {
			t.Fatalf("binding %d is offset %d source %d value %s", i, binding.Offset, binding.Value.Source, binding.Value.Value)
		}
	}
	request := fixture.Bound.Request
	principal, _ := new(big.Int).SetString(fixture.Bound.MaxPrincipal, 10)
	yield, _ := new(big.Int).SetString(fixture.Bound.MinYield, 10)
	bound, err := bindAction(action, []*big.Int{new(big.Int).SetBytes(request[:]), principal, yield})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bound, fixture.Bound.Data) {
		t.Fatal("bound calldata differs from BaseAliasPayloads.mintThreeF with the same values")
	}
	// Bound words are masked out of the leaf, so the same permission authorizes the bound call.
	if hash, err := recipes.HashLeaf(recipes.Leaf{Target: action.Leaf.Target, Value: new(big.Int), Data: bound, DataMask: action.Leaf.DataMask}); err != nil || hash != action.Leaf.Hash {
		t.Fatal("bound calldata left the committed leaf", err)
	}

	if action.Leaf.Target != baseRecipePortal || !bytes.HasPrefix(bound, baseRecipeSelector("depositTransaction(address,uint256,uint64,bool,bytes)")) {
		t.Fatal("mint action is not an OptimismPortal deposit")
	}
	deposit, err := recipes.Arguments("address", "uint256", "uint64", "bool", "bytes").Unpack(bound[4:])
	if err != nil {
		t.Fatal(err)
	}
	if deposit[0].(common.Address) != fixture.Manager || deposit[1].(*big.Int).Sign() != 0 || deposit[2].(uint64) != baseRecipePortalGas || deposit[3].(bool) {
		t.Fatalf("unexpected L2 target, value, gas limit or creation flag: %v", deposit[:4])
	}
	l2 := deposit[4].([]byte)
	if !bytes.HasPrefix(l2, baseRecipeSelector("multicall(bytes[])")) {
		t.Fatal("L2 data is not a manager multicall")
	}
	batch, err := recipes.Arguments("bytes[]").Unpack(l2[4:])
	if err != nil {
		t.Fatal(err)
	}
	calls := batch[0].([][]byte)
	zero := new(big.Int)
	want := []struct {
		target    common.Address
		signature string
		words     []any
	}{
		{fixture.Policy, "beginPushMint(address,address,uint128,uint128)", []any{baseRecipeUSDC, request, principal, yield}},
		{baseRecipeUSDC, "approve(address,uint256)", []any{request, principal}},
		{request, "mint(uint128,uint128)", []any{principal, yield}},
		{baseRecipeUSDC, "approve(address,uint256)", []any{request, zero}},
	}
	if len(calls) != len(want) {
		t.Fatalf("expected %d manager calls, got %d", len(want), len(calls))
	}
	execute := accessmanager.NewAccessManager().GetABI().Methods["execute"]
	for i, call := range calls {
		if !bytes.HasPrefix(call, execute.ID) {
			t.Fatalf("call %d is not AccessManager.execute", i)
		}
		args, err := execute.Inputs.Unpack(call[4:])
		if err != nil {
			t.Fatal(err)
		}
		data := baseRecipeSelector(want[i].signature)
		for _, word := range want[i].words {
			data = append(data, baseRecipeWord(word)...)
		}
		if args[0].(common.Address) != want[i].target || !bytes.Equal(args[1].([]byte), data) {
			t.Fatalf("call %d: target %s data %x, want %s %x", i, args[0], args[1], want[i].target, data)
		}
	}
	t.Logf("L2 target %s, gas %d, L2 data %x", deposit[0], deposit[2], l2)
}

// The fund recipe as curator-frontend pull request #781 compiles it: one venue withdrawal, an
// approval, the CCTP burn to the manager and the approval reset, with the bridged amount as input 0.
func TestFundRecipePlansThroughSDKPlanner(t *testing.T) {
	const path = "testdata/base_recipe_fund.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture baseRecipeFixture
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	recipe, err := recipes.DecodeRecipe(fixture.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	if hash, err := recipes.HashRecipe(recipe); err != nil || hash != fixture.RecipeHash {
		t.Fatal("frontend recipe commitment changed", err)
	}
	tree, err := recipes.DecodeTree(raw)
	if err != nil {
		t.Fatal(err)
	}
	executor, caller := common.HexToAddress("0x10"), common.HexToAddress("0x30")
	var simulated []byte
	chain := recipeTestChain(t, executor, caller, fixture.Account, fixture.RecipeHash, recipe, tree, &simulated)
	planner := &keeper.Planner{Chain: chain, ChainID: big.NewInt(1), Caller: caller}
	inputs := baseRecipeInputs{0: "250000000"}
	plan, err := planner.PrepareExecution(t.Context(), []keeper.Strategy{{
		Config:    keeper.Config{Name: "base-fund", Executor: executor.Hex(), Account: fixture.Account.Hex(), RecipeHash: fixture.RecipeHash.Hex(), Tree: path},
		Providers: []keeper.Provider{inputs},
	}})
	if err != nil {
		t.Fatalf("planner rejected the fund recipe: %v (failures: %v)", err, plan.Failures)
	}
	to, data, err := plan.Transaction()
	if err != nil || to != executor || len(plan.Members) != 1 || !bytes.Equal(data, simulated) {
		t.Fatal("prepared transaction is not the simulated executor call", err)
	}
	// The burn leaf is where the solver reads the chain's CCTP facts from; bound with the amount it is
	// depositForBurn(amount, domain 6, manager, USDC, no destination caller, zero fee, finality 2000).
	committed, err := recipes.ManagedActions(recipe, tree)
	if err != nil {
		t.Fatal(err)
	}
	burnMethod := tokenMessengerBinding.GetABI().Methods["depositForBurn"]
	found := false
	for _, action := range committed {
		if !bytes.HasPrefix(action.Leaf.Data, burnMethod.ID) {
			continue
		}
		found = true
		bound, err := bindAction(action, []*big.Int{big.NewInt(250000000)})
		if err != nil {
			t.Fatal(err)
		}
		args, err := burnMethod.Inputs.Unpack(bound[4:])
		if err != nil {
			t.Fatal(err)
		}
		recipient, destinationCaller := args[2].([32]byte), args[4].([32]byte)
		if args[0].(*big.Int).Int64() != 250000000 || args[1].(uint32) != 6 || common.BytesToAddress(recipient[:]) != fixture.Manager || destinationCaller != [32]byte{} || args[5].(*big.Int).Sign() != 0 || args[6].(uint32) != 2000 {
			t.Fatalf("burn = %v", args)
		}
	}
	if !found {
		t.Fatal("fund recipe has no depositForBurn action")
	}
}

func TestReadMintAndFundRecipes(t *testing.T) {
	fixture, recipe, tree := loadBaseRecipe(t)
	mint, err := readMintRecipe(recipe, tree, fixture.Manager, fixture.Policy)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readMintRecipe(recipe, tree, fixture.Manager, common.HexToAddress("0x0bad")); err == nil {
		t.Fatal("a mint recipe guarded by another policy was accepted")
	}
	if mint.Portal != baseRecipePortal || mint.FundingAsset != baseRecipeUSDC || mint.Maximum == nil || mint.Maximum.Int64() != 20_000_000 {
		t.Fatalf("mint recipe = portal %s maximum %v", mint.Portal.Hex(), mint.Maximum)
	}
	principal, yield := new(big.Int), new(big.Int)
	principal.SetString(fixture.Bound.MaxPrincipal, 10)
	yield.SetString(fixture.Bound.MinYield, 10)
	target, data, err := mint.l2Call(fixture.Bound.Request, principal, yield)
	if err != nil || target != fixture.Manager {
		t.Fatalf("l2 call target %s err %v", target.Hex(), err)
	}
	// The same bytes the adapters scripts put inside the portal deposit.
	if !bytes.Contains(fixture.Bound.Data, data) || len(data) == 0 {
		t.Fatal("l2 call is not the batch the adapters scripts build")
	}
	if _, err := readMintRecipe(recipe, tree, common.HexToAddress("0x0bad"), fixture.Policy); err == nil {
		t.Fatal("a mint recipe for another manager was accepted")
	}

	raw, err := os.ReadFile("testdata/base_recipe_fund.json")
	if err != nil {
		t.Fatal(err)
	}
	var fundFixture baseRecipeFixture
	if err = json.Unmarshal(raw, &fundFixture); err != nil {
		t.Fatal(err)
	}
	fundRecipeBody, err := recipes.DecodeRecipe(fundFixture.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	fundTree, err := recipes.DecodeTree(raw)
	if err != nil {
		t.Fatal(err)
	}
	fund, err := readFundRecipe(fundRecipeBody, fundTree, fundFixture.Manager)
	if err != nil {
		t.Fatal(err)
	}
	if fund.Domain != 6 || fund.TokenMessenger != common.HexToAddress("0x28b5a0e9C621a5BadaA536219b3a228C8168cf5d") || fund.Token != common.HexToAddress("0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48") || fund.Maximum != nil {
		t.Fatalf("fund recipe = %+v", fund)
	}
	if _, err := readFundRecipe(fundRecipeBody, fundTree, common.HexToAddress("0x0bad")); err == nil {
		t.Fatal("a fund recipe for another manager was accepted")
	}
	// Neither reader accepts the other recipe.
	if _, err := readFundRecipe(recipe, tree, fixture.Manager); err == nil {
		t.Fatal("the mint recipe was read as a fund recipe")
	}
	if _, err := readMintRecipe(fundRecipeBody, fundTree, fundFixture.Manager, fundFixture.Policy); err == nil {
		t.Fatal("the fund recipe was read as a mint recipe")
	}
}

type baseMintBatch []provider.Output

func (baseMintBatch) RecipeRequirements(provider.Snapshot, recipes.Recipe, *recipes.Tree) (keeper.RecipeRequirements, error) {
	return keeper.RecipeRequirements{Inputs: []uint{0, 1, 2}}, nil
}

func (p baseMintBatch) PrepareRecipe(context.Context, provider.Snapshot, recipes.Recipe, *recipes.Tree, map[uint]*big.Int) ([]provider.Output, error) {
	return p, nil
}

type baseBatchTestChain struct {
	offerTestChain

	executor common.Address
}

func (c baseBatchTestChain) CallContractWithCode(ctx context.Context, msg ethereum.CallMsg, at *big.Int, code []byte) ([]byte, error) {
	args, err := recipes.Arguments("bytes", "bytes[]").Unpack(msg.Data[4:])
	if err != nil || len(code) == 0 {
		return nil, errors.New("malformed SDK batch probe")
	}
	var results [][]byte
	for _, data := range args[1].([][]byte) {
		msg.Data = data
		result, err := c.CallContract(ctx, msg, at)
		if err != nil {
			return nil, err
		}
		results = append(results, result)
	}
	return recipes.Arguments("bytes[]").Pack(results)
}

func (c baseBatchTestChain) CodeAt(_ context.Context, address common.Address, _ *big.Int) ([]byte, error) {
	if address != c.executor {
		return nil, nil
	}
	return []byte{0x00}, nil
}

func TestBaseMintDepositsShareAnEthereumEnvelope(t *testing.T) {
	fixture, recipe, tree := loadBaseRecipe(t)
	executor, caller := common.HexToAddress("0x10"), common.HexToAddress("0x30")
	var simulated []byte
	chain := recipeTestChain(t, executor, caller, fixture.Account, fixture.RecipeHash, recipe, tree, &simulated)
	methods := executorbinding.NewRecipeExecutor().GetABI().Methods
	baseRead := chain.readFunc
	chain.readFunc = func(ctx context.Context, msg ethereum.CallMsg, at *big.Int) ([]byte, error) {
		if *msg.To != executor || !bytes.HasPrefix(msg.Data, methods["multicall"].ID) {
			return baseRead(ctx, msg, at)
		}
		args, err := methods["multicall"].Inputs.Unpack(msg.Data[4:])
		if err != nil {
			return nil, err
		}
		for _, data := range args[0].([][]byte) {
			msg.Data = data
			if _, err := baseRead(ctx, msg, at); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	first, second := fixture.inputs(), fixture.inputs()
	second[0] = "2"
	planner := &keeper.Planner{Chain: baseBatchTestChain{offerTestChain: chain, executor: executor}, ChainID: big.NewInt(1), Caller: caller}
	plan, err := planner.PrepareExecution(t.Context(), []keeper.Strategy{{
		Config:    keeper.Config{Name: "base-mint", Executor: executor.Hex(), Account: fixture.Account.Hex(), Tree: baseRecipePath},
		Providers: []keeper.Provider{baseMintBatch{{Inputs: first}, {Inputs: second}}},
	}})
	if err != nil {
		t.Fatalf("SDK rejected the mint batch: %v (members: %+v)", err, plan.Failures)
	}
	target, data, err := plan.Transaction()
	if err != nil || target != executor || !bytes.HasPrefix(data, methods["multicall"].ID) {
		t.Fatalf("expected one executor multicall, got %s and %v", target.Hex(), err)
	}
	args, err := methods["multicall"].Inputs.Unpack(data[4:])
	if err != nil || len(args[0].([][]byte)) != 2 {
		t.Fatalf("want two mint deposits: %v", err)
	}
}
