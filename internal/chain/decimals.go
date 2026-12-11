package chain

import (
	"context"
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/erc20"
)

// erc20B is the generated minimal ERC-20 binding (decimals() only) this cache packs/unpacks through.
var erc20B = erc20.NewERC20()

// Decimals is a concurrency-safe, multicall-backed cache of ERC-20 token decimals. Token decimals are
// immutable, so a value is read once and memoized. Solvers serve quotes/refreshes concurrently, so the
// cache is mutex-guarded. It is a generic cross-solver primitive (both the RFQ and OEV readers need
// it), so it lives in the chain layer next to Multicall.
type Decimals struct {
	chain interface {
		Multicall(ctx context.Context, calls []Call) ([]CallResult, error)
	}
	mu    sync.Mutex
	cache map[common.Address]int
	// Presence also bounds optional log enrichment to the trusted startup/inventory universe.
	symbols map[common.Address]string
}

// NewDecimals builds a decimals cache over the given client.
func NewDecimals(c *Client) *Decimals {
	return &Decimals{chain: c, cache: make(map[common.Address]int)}
}

// Get returns token's decimals, reading (and caching) it on a miss.
func (d *Decimals) Get(ctx context.Context, token common.Address) (int, error) {
	d.mu.Lock()
	if v, ok := d.cache[token]; ok {
		d.mu.Unlock()
		return v, nil
	}
	d.mu.Unlock()

	// AllowFailure keeps a reverting decimals() from reverting the whole multicall, so its payload survives.
	res, err := d.chain.Multicall(ctx, []Call{{Target: token, AllowFailure: true, Data: erc20B.PackDecimals()}})
	if err != nil {
		return 0, err
	}
	if len(res) != 1 {
		return 0, errors.Errorf("erc20.decimals() for %s: multicall returned %d results, want 1", token, len(res))
	}
	v, err := decimalValue(token, res[0])
	if err == nil {
		d.store(token, v)
	}
	return v, err
}

// DecimalResult holds either a cached/decoded value or the failure of this token's getter.
type DecimalResult struct {
	Value int
	Err   error
}

// LookupMany reads every uncached token once in a single multicall. It exposes each
// contract failure so strict consumers can reject a route with the original reason.
// A malformed aggregate or a transport failure invalidates the entire operation.
func (d *Decimals) LookupMany(ctx context.Context, tokens []common.Address) (map[common.Address]DecimalResult, error) {
	return d.lookupMany(ctx, tokens, true)
}

// GetMany returns only cached and successfully decoded values. Optional metadata
// consumers tolerate missing sub-results and retry unresolved tokens on a later read.
func (d *Decimals) GetMany(ctx context.Context, tokens []common.Address) (map[common.Address]int, error) {
	results, err := d.lookupMany(ctx, tokens, false)
	if err != nil {
		return nil, err
	}
	values := make(map[common.Address]int, len(results))
	for token, result := range results {
		if result.Err == nil {
			values[token] = result.Value
		}
	}
	return values, nil
}

func (d *Decimals) lookupMany(ctx context.Context, tokens []common.Address, requireCount bool) (map[common.Address]DecimalResult, error) {
	out := make(map[common.Address]DecimalResult, len(tokens))
	var miss []common.Address
	d.mu.Lock()
	for _, t := range tokens {
		if _, seen := out[t]; seen {
			continue
		}
		value, cached := d.cache[t]
		out[t] = DecimalResult{Value: value}
		if !cached {
			miss = append(miss, t)
		}
	}
	d.mu.Unlock()
	if len(miss) == 0 {
		return out, nil
	}

	calls := make([]Call, len(miss))
	data := erc20B.PackDecimals()
	for i, t := range miss {
		calls[i] = Call{Target: t, AllowFailure: true, Data: data}
	}
	res, err := d.chain.Multicall(ctx, calls)
	if err != nil {
		return nil, err
	}
	if requireCount && len(res) != len(calls) {
		return nil, errors.Errorf("erc20.decimals() multicall returned %d results, want %d", len(res), len(calls))
	}
	for i, call := range calls {
		if i >= len(res) {
			delete(out, call.Target)
			continue
		}
		value, readErr := decimalValue(call.Target, res[i])
		if readErr == nil {
			d.store(call.Target, value)
		}
		out[call.Target] = DecimalResult{Value: value, Err: readErr}
	}
	return out, nil
}

func decimalValue(token common.Address, result CallResult) (int, error) {
	if !result.Success {
		return 0, errors.Errorf("erc20.decimals() reverted for %s: %s", token, plainReverts.Describe(result.ReturnData))
	}
	return decodeDecimals(result.ReturnData)
}

func (d *Decimals) store(token common.Address, v int) {
	d.mu.Lock()
	d.cache[token] = v
	d.mu.Unlock()
}

func decodeDecimals(data []byte) (int, error) {
	v, err := erc20B.UnpackDecimals(data)
	if err != nil {
		return 0, errors.Errorf("unpack decimals: %w", err)
	}
	return int(v), nil
}
