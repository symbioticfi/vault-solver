// Package permit resolves and encodes token authorizations for native
// and Merkle RFQ fills. The Executor remains the only transaction target.
package permit

import (
	"bytes"
	"context"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/api/rfqbackendinternal"
	"github.com/symbioticfi/vault-solver/internal/chain"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/parse"
	"github.com/symbioticfi/vault-solver/internal/signer"
)

var (
	executorBinding = executor.NewExecutor()
	decoder         = liquidlane.RevertDecoder(&executor.ExecutorMetaData)
)

// ParseReactor validates the optional pin for the Executor's immutable spender.
func ParseReactor(raw string, filler common.Address) (common.Address, error) {
	if raw == "" {
		return common.Address{}, nil
	}
	reactor, err := parse.NonZeroAddress(raw, "reactor")
	if err != nil {
		return common.Address{}, err
	}
	if reactor == filler {
		return common.Address{}, errors.New("configured reactor must differ from executor")
	}
	return reactor, nil
}

type multicaller interface {
	Multicall(ctx context.Context, calls []chain.Call) ([]chain.CallResult, error)
}

// Resolver verifies the Executor before use and looks up each attempted fill.
type Resolver interface {
	Initialize(ctx context.Context) error
	Resolve(ctx context.Context, orderID string) (*Authorization, error)
}

// Client is initialized once before polling. Concurrent lookups share no signature state.
type Client struct {
	filler, caller common.Address
	configured     common.Address
	verified       bool
	chain          multicaller
	api            *rfqbackendinternal.APIClient
}

func New(reactor common.Address, backend string, filler common.Address, reader multicaller, keeper signer.Signer) (*Client, error) {
	if reader == nil {
		return nil, errors.New("Executor verification requires the host chain")
	}
	if filler == (common.Address{}) {
		return nil, errors.New("Executor address is zero")
	}
	if keeper == nil || keeper.Address() == (common.Address{}) {
		return nil, errors.New("Executor verification requires the host signer")
	}
	return &Client{chain: reader, filler: filler, configured: reactor, caller: keeper.Address(), api: newAPI(backend)}, nil
}

func newAPI(backend string) *rfqbackendinternal.APIClient {
	cfg := rfqbackendinternal.NewConfiguration()
	cfg.Servers = rfqbackendinternal.ServerConfigurations{{URL: strings.TrimRight(backend, "/")}}
	cfg.HTTPClient = &http.Client{
		Timeout:       10 * time.Second,
		Transport:     observability.TraceTransport(http.DefaultTransport, "rfq-permit"),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return rfqbackendinternal.NewAPIClient(cfg)
}

// Initialize checks both permit entrypoints, spender and keeper at one head.
// Multicall3 has no caller privileges, so both must revert with NotCaller.
// Legacy Executors revert without that error and would run native swaps twice.
func (c *Client) Initialize(ctx context.Context) error {
	c.verified = false
	const maxCallers = 256
	empty := executor.IReactorOrder{Request: executor.IReactorRequest{
		AmountIn: new(big.Int), Nonce: new(big.Int), Deadline: new(big.Int),
	}}
	probes := [...]struct {
		name string
		data []byte
	}{
		{"fillWithPermit", executorBinding.PackFillWithPermit(empty, nil, nil, nil, nil, 0, [32]byte{}, [32]byte{})},
		{"fillWithPermitBytes", executorBinding.PackFillWithPermitBytes(empty, nil, nil, nil, nil, nil)},
	}
	calls := make([]chain.Call, 0, len(probes)+1+maxCallers)
	for _, probe := range probes {
		calls = append(calls, chain.Call{Target: c.filler, Data: probe.data, AllowFailure: true})
	}
	calls = append(calls, chain.Call{Target: c.filler, Data: executorBinding.PackREACTOR(), AllowFailure: true})
	for i := range maxCallers {
		calls = append(calls, chain.Call{Target: c.filler, Data: executorBinding.PackCallers(big.NewInt(int64(i))), AllowFailure: true})
	}
	results, err := c.chain.Multicall(ctx, calls)
	if err != nil {
		return errors.Errorf("probe executor %s: %w", c.filler.Hex(), decoder.Explain(err))
	}
	if len(results) != len(calls) {
		return errors.Errorf("probe executor: got %d results for %d checks", len(results), len(calls))
	}
	for i, probe := range probes {
		if results[i].Success {
			return errors.Errorf("executor accepted %s from Multicall3", probe.name)
		}
		if !bytes.Equal(results[i].ReturnData, executor.ExecutorNotCallerErrorID().Bytes()[:4]) {
			return errors.Errorf("executor %s expected NotCaller(), got %s", probe.name, decoder.Describe(results[i].ReturnData))
		}
	}
	spender := results[len(probes)]
	if !spender.Success {
		return errors.Errorf("executor REACTOR reverted: %s", decoder.Describe(spender.ReturnData))
	}
	reactor, err := executorBinding.UnpackREACTOR(spender.ReturnData)
	if err != nil {
		return errors.Errorf("decode executor REACTOR: %w", err)
	}
	if reactor == (common.Address{}) || reactor == c.filler {
		return errors.Errorf("invalid REACTOR %s on executor %s", reactor.Hex(), c.filler.Hex())
	}
	if c.configured != (common.Address{}) && reactor != c.configured {
		return errors.Errorf("executor REACTOR %s differs from configured reactor %s", reactor.Hex(), c.configured.Hex())
	}
	for i, result := range results[len(probes)+1:] {
		if !result.Success {
			return errors.Errorf("keeper %s is not authorized: executor callers(%d) reverted: %s", c.caller.Hex(), i, decoder.Describe(result.ReturnData))
		}
		caller, err := executorBinding.UnpackCallers(result.ReturnData)
		if err != nil {
			return errors.Errorf("decode executor callers(%d): %w", i, err)
		}
		if caller == c.caller {
			c.verified = true
			return nil
		}
	}
	return errors.Errorf("keeper %s missing from first %d executor callers", c.caller.Hex(), maxCallers)
}

// Authorization exists only for the current fill attempt.
type Authorization struct {
	v    uint8
	r, s [32]byte
	// A non-nil pointer selects the bytes overload, even for an empty approval.
	contractSignature *[]byte
}

// Resolve accepts only an explicit null as an ordinary approval. Do not include
// response bodies, generated decoder errors or signature material in diagnostics.
func (c *Client) Resolve(ctx context.Context, orderID string) (*Authorization, error) {
	if !c.verified {
		return nil, errors.New("executor verification has not succeeded")
	}
	if orderID == "" {
		return nil, errors.New("permit order ID is empty")
	}
	result, response, err := c.api.RFQAPI.ApiInternalV1OrdersOrderIdPermitGet(ctx, orderID).Filler(strings.ToLower(c.filler.Hex())).Execute()
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil || response == nil || response.StatusCode != http.StatusOK || result == nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if response == nil {
			return nil, errors.New("permit endpoint did not return a response")
		}
		return nil, errors.Errorf("permit endpoint returned HTTP %d without a usable signature", response.StatusCode)
	}
	signature, present := result.GetPermitSignatureOk()
	if !present {
		return nil, errors.New("permit response is missing permitSignature")
	}
	if encoding, ok := result.GetPermitEncodingOk(); ok {
		if *encoding != "bytes" {
			return nil, errors.New("unsupported permitEncoding")
		}
		if signature == nil {
			return nil, errors.New("bytes permit requires a non-null permitSignature")
		}
		// Keep the backend's bound on the opaque ERC-1271 payload before decoding.
		const maxPermitBytes = 8192
		if !strings.HasPrefix(*signature, "0x") || len(*signature) > 2+2*maxPermitBytes {
			return nil, errors.New("bytes permitSignature must start with 0x and contain at most 8192 bytes")
		}
		sig, err := hexutil.Decode(*signature)
		if err != nil {
			return nil, errors.New("invalid bytes permitSignature hex")
		}
		return &Authorization{contractSignature: &sig}, nil
	}
	if signature == nil {
		return nil, nil
	}
	return parseSignature(*signature)
}

func parseSignature(signature string) (*Authorization, error) {
	if len(signature) != 132 || !strings.HasPrefix(signature, "0x") {
		return nil, errors.New("permitSignature must contain exactly 65 hex-encoded bytes")
	}
	sig, err := hexutil.Decode(signature)
	if err != nil {
		return nil, errors.New("invalid permitSignature hex")
	}
	if sig[64] != 27 && sig[64] != 28 {
		return nil, errors.New("permitSignature v must be 27 or 28")
	}
	if !crypto.ValidateSignatureValues(sig[64]-27, new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:64]), true) {
		return nil, errors.New("permitSignature r or s is not canonical")
	}
	return &Authorization{v: sig[64], r: [32]byte(sig[:32]), s: [32]byte(sig[32:64])}, nil
}

// PackFill appends only the signature. The Executor derives the permit terms
// from the signed order and its immutable Reactor.
func (a *Authorization) PackFill(order executor.IReactorOrder, protocolSig []byte, swaps []executor.IReactorSwapInput, discounts []executor.IReactorDiscountSwapInput, data []byte) ([]byte, error) {
	if a == nil {
		return executorBinding.TryPackFill(order, protocolSig, swaps, discounts, data)
	}
	if a.contractSignature != nil {
		return executorBinding.TryPackFillWithPermitBytes(order, protocolSig, swaps, discounts, data, *a.contractSignature)
	}
	return executorBinding.TryPackFillWithPermit(order, protocolSig, swaps, discounts, data, a.v, a.r, a.s)
}
