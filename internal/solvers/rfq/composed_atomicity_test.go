package rfq

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"math/big"
	"os"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethmath "github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/core/state"
	"github.com/ethereum/go-ethereum/core/tracing"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/core/vm/runtime"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/signer/core/apitypes"

	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/api/bindings/rfq/reactor"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/lifiroute"
)

// Use the captured KPK native Executor and Reactor in a fresh local EVM.
// Only the registry, tokens, Liquid Lane funding and routing venue are fixtures.
func TestComposedNativeFillAtomicity(t *testing.T) {
	evm, order, signOrder := newComposedAtomicityEVM(t)
	configuredOutput := order.Outputs[0]
	signed := signOrder(order)
	ready := evm.fill(order, signed, 82, 82)
	panicSelector := common.FromHex("0x4e487b71")
	evm.rejectFill(ready, panicSelector) // Swapper starts with zero Reactor allowance.
	evm.assertUnfilled(order)

	evm.mustCall(order.Swapper, evm.rwa, approvalBinding.PackApprove(evm.reactor, order.Request.AmountIn))
	evm.cfg.Time = order.Request.Deadline.Uint64() + 1
	evm.rejectFill(ready, evm.reactorError("ExpiredRequest"))
	evm.assertUnfilled(order)
	evm.cfg.Time--

	for _, wrong := range []executor.IReactorOutput{
		{Token: evm.settlement, Amount: configuredOutput.Amount, Recipient: configuredOutput.Recipient},
		{Token: configuredOutput.Token, Amount: configuredOutput.Amount, Recipient: order.Swapper},
		{Token: configuredOutput.Token, Amount: big.NewInt(81), Recipient: configuredOutput.Recipient},
	} {
		changed := order
		changed.Outputs = []executor.IReactorOutput{wrong}
		evm.rejectFill(evm.fill(changed, signOrder(changed), 82, 82), evm.reactorError("InvalidOutput"))
		evm.assertUnfilled(order)
	}

	routerMinimum := evm.swapFixtureABI.Errors["BelowMinimum"]
	// The router moves both of its fixture tokens before it rejects the conversion minimum.
	evm.rejectFill(evm.fill(order, signed, 81, 82), routerMinimum.ID[:4])
	evm.assertUnfilled(order)
	// Even when the route accepts its output, Reactor still enforces the signed terms.
	evm.rejectFill(evm.fill(order, signed, 81, 81), panicSelector)
	evm.assertUnfilled(order)
	evm.assertAmount(evm.rwa, "allowance", 100, order.Swapper, evm.reactor)

	// Retry the same signed order and nonce with a route that can pay the final amount.
	evm.mustCall(evm.caller, evm.executor, ready)
	evm.assertAmount(evm.rwa, "balanceOf", 0, order.Swapper)
	evm.assertAmount(evm.rwa, "balanceOf", 100, evm.adapter)
	evm.assertAmount(evm.settlement, "balanceOf", 90, evm.router)
	evm.assertAmount(evm.settlement, "balanceOf", 0, order.Swapper)
	evm.assertAmount(evm.settlement, "balanceOf", 0, configuredOutput.Recipient)
	evm.assertAmount(evm.settlement, "balanceOf", 0, evm.executor)
	evm.assertAmount(evm.settlement, "allowance", 0, evm.executor, evm.router)
	evm.assertAmount(evm.final, "balanceOf", 0, order.Swapper)
	evm.assertAmount(evm.final, "balanceOf", 82, configuredOutput.Recipient)
	evm.assertNonce(order, true)

	evm.rejectFill(ready, evm.reactorError("NonceUsed"))
	evm.assertAmount(evm.final, "balanceOf", 82, configuredOutput.Recipient)
}

type composedArtifact struct {
	ABI      abi.ABI       `json:"abi"`
	Bytecode hexutil.Bytes `json:"bytecode"`
}

type composedAtomicityEVM struct {
	t                         *testing.T
	cfg                       runtime.Config
	caller, executor, reactor common.Address
	rwa, settlement, final    common.Address
	adapter, router           common.Address
	tokenABI, swapFixtureABI  abi.ABI
}

func newComposedAtomicityEVM(t *testing.T) (*composedAtomicityEVM, executor.IReactorOrder, func(executor.IReactorOrder) []byte) {
	t.Helper()
	var captured struct {
		Proxy                  common.Address `json:"proxy"`
		Reactor                common.Address `json:"reactor"`
		ImplementationCode     hexutil.Bytes  `json:"implementationCode"`
		ImplementationCodeHash common.Hash    `json:"implementationCodeHash"`
		ReactorFactory         common.Address `json:"reactorFactory"`
		ReactorCode            hexutil.Bytes  `json:"reactorCode"`
		ReactorCodeHash        common.Hash    `json:"reactorCodeHash"`
	}
	var pinned struct {
		Contracts map[string]composedArtifact `json:"contracts"`
	}
	var local composedArtifact
	readComposedFixture(t, "testdata/composed-mainnet-contracts.json", &captured)
	if crypto.Keccak256Hash(captured.ImplementationCode) != captured.ImplementationCodeHash ||
		crypto.Keccak256Hash(captured.ReactorCode) != captured.ReactorCodeHash {
		t.Fatal("captured Executor or Reactor bytecode does not match its hash")
	}
	readComposedFixture(t, "../merkle/rfq/testdata/outer-fill/artifacts.json", &pinned)
	readComposedFixture(t, "testdata/composed-settlement.json", &local)
	db, err := state.New(types.EmptyRootHash, state.NewDatabaseForTesting())
	if err != nil {
		t.Fatal(err)
	}
	caller := common.HexToAddress("0x7101")
	evm := &composedAtomicityEVM{
		t: t, cfg: runtime.Config{State: db, Origin: caller, Time: 1_000, GasLimit: 3_000_000},
		caller: caller, executor: captured.Proxy, reactor: captured.Reactor,
		tokenABI: pinned.Contracts["FixtureToken"].ABI, swapFixtureABI: local.ABI,
	}
	evm.rwa = evm.deploy(pinned.Contracts["FixtureToken"])
	evm.settlement = evm.deploy(pinned.Contracts["FixtureToken"])
	evm.final = evm.deploy(pinned.Contracts["FixtureToken"])
	evm.adapter = evm.deploy(local, evm.settlement)
	evm.router = evm.deploy(local, evm.settlement)
	registry := evm.deploy(pinned.Contracts["FixtureWorld"], evm.settlement)
	db.SetCode(captured.ReactorFactory, db.GetCode(registry), tracing.CodeChangeUnspecified)
	db.SetCode(evm.reactor, captured.ReactorCode, tracing.CodeChangeUnspecified)
	// Give the unmodified implementation fresh storage at the proxy address.
	// This models delegatecall storage without involving proxy administration.
	db.SetCode(evm.executor, captured.ImplementationCode, tracing.CodeChangeUnspecified)
	evm.mustCall(caller, evm.executor, executorBinding.PackInitialize(caller, []common.Address{caller}))

	swapper, protocol := composedTestKey(t), composedTestKey(t)
	order := executor.IReactorOrder{
		Swapper: crypto.PubkeyToAddress(swapper.PublicKey), Filler: evm.executor,
		Request: executor.IReactorRequest{
			TokenIn: evm.rwa, AmountIn: big.NewInt(100), Deadline: big.NewInt(2_000), Nonce: big.NewInt(3),
			Protocol: crypto.PubkeyToAddress(protocol.PublicKey),
			Outputs:  []executor.IReactorOutput{{Token: evm.final, Recipient: common.HexToAddress("0x7201"), Amount: big.NewInt(82)}},
		},
	}
	order.Outputs = order.Request.Outputs
	request := apitypes.TypedDataMessage{
		"tokenIn": order.Request.TokenIn.Hex(), "amountIn": order.Request.AmountIn.String(),
		"outputs":  composedTypedOutputs(order.Request.Outputs),
		"deadline": order.Request.Deadline.String(), "nonce": order.Request.Nonce.String(), "protocol": order.Request.Protocol.Hex(),
	}
	order.SwapperSignature = composedSign(t, swapper, evm.reactor, "Request", request)
	signOrder := func(order executor.IReactorOrder) []byte {
		return composedSign(t, protocol, evm.reactor, "Order", apitypes.TypedDataMessage{
			"request": request, "swapperSignature": hexutil.Encode(order.SwapperSignature), "swapper": order.Swapper.Hex(),
			"filler": order.Filler.Hex(), "outputs": composedTypedOutputs(order.Outputs),
		})
	}
	evm.mustCall(caller, evm.rwa, evm.pack(evm.tokenABI, "mint", order.Swapper, order.Request.AmountIn))
	evm.mustCall(caller, evm.settlement, evm.pack(evm.tokenABI, "mint", evm.adapter, big.NewInt(90)))
	evm.mustCall(caller, evm.final, evm.pack(evm.tokenABI, "mint", evm.router, big.NewInt(82)))
	return evm, order, signOrder
}

func (e *composedAtomicityEVM) fill(order executor.IReactorOrder, signature []byte, output, minimum int64) []byte {
	e.t.Helper()
	discounted := executor.IReactorDiscountSwapInput{
		Adapter: e.adapter, Recipient: e.executor, AmountIn: order.Request.AmountIn,
		DiscountSwap: executor.ILiquidLaneAdapterDiscountSwap{
			Discount:         executor.ILiquidLaneAdapterDiscount{TokenToRedeem: e.rwa, Discount: new(big.Int), Nonce: new(big.Int), Deadline: order.Request.Deadline},
			ProtocolDeadline: order.Request.Deadline,
		},
	}
	amount := big.NewInt(90)
	data := e.pack(e.swapFixtureABI, "convert", e.final, e.executor, amount, big.NewInt(output), big.NewInt(minimum))
	calls := conversionCalls(e.settlement, amount, lifiroute.Quote{Router: e.router, Data: data})
	calldata, err := encodeFill(order, signature, nil, []executor.IReactorDiscountSwapInput{discounted}, calls...)
	if err != nil {
		e.t.Fatal(err)
	}
	return calldata
}

func (e *composedAtomicityEVM) assertUnfilled(order executor.IReactorOrder) {
	e.t.Helper()
	recipient := order.Request.Outputs[0].Recipient
	e.assertAmount(e.rwa, "balanceOf", 100, order.Swapper)
	e.assertAmount(e.rwa, "balanceOf", 0, e.adapter)
	e.assertAmount(e.settlement, "balanceOf", 90, e.adapter)
	e.assertAmount(e.settlement, "balanceOf", 0, e.router)
	e.assertAmount(e.settlement, "balanceOf", 0, e.executor)
	e.assertAmount(e.settlement, "balanceOf", 0, order.Swapper)
	e.assertAmount(e.settlement, "balanceOf", 0, recipient)
	e.assertAmount(e.settlement, "allowance", 0, e.executor, e.router)
	e.assertAmount(e.final, "balanceOf", 82, e.router)
	e.assertAmount(e.final, "balanceOf", 0, e.executor)
	e.assertAmount(e.final, "balanceOf", 0, order.Swapper)
	e.assertAmount(e.final, "balanceOf", 0, recipient)
	e.assertNonce(order, false)
}

func (e *composedAtomicityEVM) assertAmount(token common.Address, method string, want int64, args ...any) {
	e.t.Helper()
	data := e.mustCall(e.caller, token, e.pack(e.tokenABI, method, args...))
	if got := new(big.Int).SetBytes(data); got.Cmp(big.NewInt(want)) != 0 {
		e.t.Fatalf("%s %s %v: got %s, want %d", token.Hex(), method, args, got, want)
	}
}

func (e *composedAtomicityEVM) assertNonce(order executor.IReactorOrder, want bool) {
	e.t.Helper()
	binding := reactor.NewReactor()
	data := e.mustCall(e.caller, e.reactor, binding.PackIsUsedNonce(order.Swapper, order.Request.Nonce))
	got, err := binding.UnpackIsUsedNonce(data)
	if err != nil || got != want {
		e.t.Fatalf("nonce used = %t, want %t: %v", got, want, err)
	}
}

func (e *composedAtomicityEVM) reactorError(name string) []byte {
	contractError := reactor.NewReactor().GetABI().Errors[name]
	return contractError.ID[:4]
}

func (e *composedAtomicityEVM) rejectFill(data, want []byte) {
	e.t.Helper()
	e.cfg.Origin = e.caller
	ret, _, err := runtime.Call(e.executor, data, &e.cfg)
	if err == nil || !bytes.HasPrefix(ret, want) {
		e.t.Fatalf("fill result %x, %v; want revert %x", ret, err, want)
	}
}

func (e *composedAtomicityEVM) mustCall(from, target common.Address, data []byte) []byte {
	e.t.Helper()
	e.cfg.Origin = from
	out, _, err := runtime.Call(target, data, &e.cfg)
	if err != nil {
		e.t.Fatalf("call %s selector %x: %v (return %x)", target.Hex(), data[:4], err, out)
	}
	return out
}

func (e *composedAtomicityEVM) deploy(artifact composedArtifact, args ...any) common.Address {
	e.t.Helper()
	e.cfg.Origin = e.caller
	params, err := artifact.ABI.Constructor.Inputs.Pack(args...)
	if err != nil {
		e.t.Fatal(err)
	}
	_, address, _, err := runtime.Create(append(bytes.Clone(artifact.Bytecode), params...), &e.cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	return address
}

func (e *composedAtomicityEVM) pack(binding abi.ABI, method string, args ...any) []byte {
	e.t.Helper()
	data, err := binding.Pack(method, args...)
	if err != nil {
		e.t.Fatal(err)
	}
	return data
}

func readComposedFixture(t *testing.T, path string, output any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, output); err != nil {
		t.Fatal(err)
	}
}

func composedTestKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func composedTypedOutputs(outputs []executor.IReactorOutput) []any {
	typed := make([]any, len(outputs))
	for i, output := range outputs {
		typed[i] = apitypes.TypedDataMessage{"token": output.Token.Hex(), "amount": output.Amount.String(), "recipient": output.Recipient.Hex()}
	}
	return typed
}

func composedSign(t *testing.T, key *ecdsa.PrivateKey, target common.Address, primary string, message apitypes.TypedDataMessage) []byte {
	t.Helper()
	typed := apitypes.TypedData{
		Types: apitypes.Types{
			"EIP712Domain": {{Name: "name", Type: "string"}, {Name: "version", Type: "string"}, {Name: "chainId", Type: "uint256"}, {Name: "verifyingContract", Type: "address"}},
			"Output":       {{Name: "token", Type: "address"}, {Name: "amount", Type: "uint256"}, {Name: "recipient", Type: "address"}},
			"Request":      {{Name: "tokenIn", Type: "address"}, {Name: "amountIn", Type: "uint256"}, {Name: "outputs", Type: "Output[]"}, {Name: "deadline", Type: "uint256"}, {Name: "nonce", Type: "uint256"}, {Name: "protocol", Type: "address"}},
			"Order":        {{Name: "request", Type: "Request"}, {Name: "swapperSignature", Type: "bytes"}, {Name: "swapper", Type: "address"}, {Name: "filler", Type: "address"}, {Name: "outputs", Type: "Output[]"}},
		},
		PrimaryType: primary,
		Domain:      apitypes.TypedDataDomain{Name: "Reactor", Version: "1", ChainId: (*ethmath.HexOrDecimal256)(big.NewInt(1)), VerifyingContract: target.Hex()},
		Message:     message,
	}
	digest, _, err := apitypes.TypedDataAndHash(typed)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := crypto.Sign(digest, key)
	if err != nil {
		t.Fatal(err)
	}
	sig[64] += 27
	return sig
}
