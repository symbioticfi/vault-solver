// Package permit resolves and encodes exact ERC-2612 authorizations for native
// and Merkle RFQ fills. The Executor remains the only transaction target.
package permit

import (
	"context"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/erc20"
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
	tokenBinding    = erc20.NewERC20()
	decoder         = liquidlane.RevertDecoder(&executor.ExecutorMetaData)
)

// Settings enables permit orders and optionally pins the Executor's immutable Reactor.
type Settings struct {
	SupportsPermit bool
	Reactor        common.Address
}

func Parse(enabled bool, reactor string, filler common.Address, quoteOnly bool) (Settings, error) {
	cfg := Settings{SupportsPermit: enabled}
	if reactor != "" {
		var err error
		if cfg.Reactor, err = parse.Address(reactor, "reactor"); err != nil {
			return Settings{}, err
		}
	}
	switch {
	case enabled && quoteOnly:
		return Settings{}, errors.New("supportsPermit requires a filling solver")
	case enabled && filler == (common.Address{}):
		return Settings{}, errors.New("supportsPermit requires a nonzero executor")
	case enabled && reactor != "" && (cfg.Reactor == (common.Address{}) || cfg.Reactor == filler):
		return Settings{}, errors.New("configured permit reactor must be nonzero and distinct from executor")
	}
	return cfg, nil
}

type multicaller interface {
	Multicall(ctx context.Context, calls []chain.Call) ([]chain.CallResult, error)
}

// Client checks Executor capabilities before polling. Only an opted-in solver
// has a private API client. The spender is always read from the Executor.
type Client struct {
	filler, caller common.Address
	configured     common.Address
	reactor        common.Address
	chain          multicaller
	api            *rfqbackendinternal.APIClient
}

func New(cfg Settings, backend string, filler common.Address, reader multicaller, keeper signer.Signer) (*Client, error) {
	if reader == nil {
		return nil, errors.New("Executor capability probe requires the host chain")
	}
	c := &Client{chain: reader, filler: filler, configured: cfg.Reactor}
	if cfg.SupportsPermit {
		if keeper == nil || keeper.Address() == (common.Address{}) {
			return nil, errors.New("supportsPermit requires the host signer")
		}
		c.caller = keeper.Address()
		c.api = newAPI(backend)
	}
	return c, nil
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

// Initialize returns whether native swaps need explicit callback calls, even
// when permits are disabled. Legacy Executors revert on the unknown selector.
// Fetch all enabled checks at one head, matching the bounded caller scan in
// the UniswapX solver. Initialization finishes before any order or quote.
func (c *Client) Initialize(ctx context.Context) (bool, error) {
	if c == nil {
		return false, nil
	}
	const maxCallers = 256
	calls := []chain.Call{{Target: c.filler, Data: executorBinding.PackSupportsPreCalls(), AllowFailure: true}}
	if c.api != nil {
		calls = append(calls, chain.Call{Target: c.filler, Data: executorBinding.PackREACTOR(), AllowFailure: true})
		for i := range maxCallers {
			calls = append(calls, chain.Call{Target: c.filler, Data: executorBinding.PackCallers(big.NewInt(int64(i))), AllowFailure: true})
		}
	}
	results, err := c.chain.Multicall(ctx, calls)
	if err != nil {
		return false, errors.Errorf("probe executor %s: %w", c.filler.Hex(), decoder.Explain(err))
	}
	if len(results) != len(calls) {
		return false, errors.Errorf("probe executor: got %d results for %d checks", len(results), len(calls))
	}
	probe := results[0]
	if !probe.Success {
		if c.api == nil && len(probe.ReturnData) == 0 {
			return false, nil
		}
		return false, errors.Errorf("executor supportsPreCalls reverted: %s", decoder.Describe(probe.ReturnData))
	}
	if len(probe.ReturnData) != 32 {
		return false, errors.Errorf("executor supportsPreCalls returned %d bytes, expected 32", len(probe.ReturnData))
	}
	supported, err := executorBinding.UnpackSupportsPreCalls(probe.ReturnData)
	if err != nil {
		return false, errors.Errorf("decode executor supportsPreCalls: %w", err)
	}
	if c.api == nil {
		return supported, nil
	}
	if !supported {
		return false, errors.New("supportsPermit requires executor supportsPreCalls to be true")
	}
	if !results[1].Success {
		return false, errors.Errorf("executor REACTOR reverted: %s", decoder.Describe(results[1].ReturnData))
	}
	reactor, err := executorBinding.UnpackREACTOR(results[1].ReturnData)
	if err != nil {
		return false, errors.Errorf("decode executor REACTOR: %w", err)
	}
	if reactor == (common.Address{}) || reactor == c.filler {
		return false, errors.Errorf("invalid REACTOR %s on executor %s", reactor.Hex(), c.filler.Hex())
	}
	if c.configured != (common.Address{}) && reactor != c.configured {
		return false, errors.Errorf("executor REACTOR %s differs from configured reactor %s", reactor.Hex(), c.configured.Hex())
	}
	for i, result := range results[2:] {
		if !result.Success {
			return false, errors.Errorf("keeper %s is not authorized: executor callers(%d) reverted: %s", c.caller.Hex(), i, decoder.Describe(result.ReturnData))
		}
		caller, err := executorBinding.UnpackCallers(result.ReturnData)
		if err != nil {
			return false, errors.Errorf("decode executor callers(%d): %w", i, err)
		}
		if caller == c.caller {
			c.reactor = reactor
			return true, nil
		}
	}
	return false, errors.Errorf("keeper %s missing from first %d executor callers", c.caller.Hex(), maxCallers)
}

// Authorization exists only for the current fill attempt.
type Authorization struct {
	reactor common.Address
	v       uint8
	r, s    [32]byte
}

// Resolve fails closed for a flagged order. Do not include response bodies,
// generated decoder errors or signature material in logs or tracing.
func (c *Client) Resolve(ctx context.Context, orderID string, required bool) (*Authorization, error) {
	if !required {
		return nil, nil
	}
	if c == nil || c.api == nil || c.reactor == (common.Address{}) {
		return nil, errors.New("order requires a permit but executor permit support has not been enabled and verified")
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
	return parseSignature(c.reactor, result.PermitSignature)
}

func parseSignature(reactor common.Address, signature string) (*Authorization, error) {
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
	return &Authorization{reactor: reactor, v: sig[64], r: [32]byte(sig[:32]), s: [32]byte(sig[32:64])}, nil
}

// PackFill builds only the ERC-2612 call derived from this signed order and
// the verified Reactor. A previously consumed permit may revert. Reactor still
// enforces sufficient allowance when it collects the input immediately after.
func (a *Authorization) PackFill(order executor.IReactorOrder, protocolSig []byte, swaps []executor.IReactorSwapInput, discounts []executor.IReactorDiscountSwapInput, data []byte) ([]byte, error) {
	if a == nil {
		return executorBinding.TryPackFill(order, protocolSig, swaps, discounts, data)
	}
	request := order.Request
	input, err := tokenBinding.TryPackPermit(order.Swapper, a.reactor, request.AmountIn, request.Deadline, a.v, a.r, a.s)
	if err != nil {
		return nil, errors.Errorf("pack ERC-2612 permit: %w", err)
	}
	preCalls := []executor.IExecutorPreCall{{Target: request.TokenIn, Value: new(big.Int), Data: input, AllowFailure: true}}
	return executorBinding.TryPackFillWithPreCalls(order, protocolSig, swaps, discounts, data, preCalls)
}
