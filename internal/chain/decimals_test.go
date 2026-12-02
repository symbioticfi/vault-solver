package chain

import (
	"context"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
)

type decimalsMulticall struct {
	results []CallResult
	calls   []Call
	err     error
	batches int
}

func (m *decimalsMulticall) Multicall(_ context.Context, calls []Call) ([]CallResult, error) {
	m.batches++
	m.calls = calls
	return m.results, m.err
}

func TestDecimalsGetNamesTheRevert(t *testing.T) {
	t.Parallel()
	str, _ := abi.NewType("string", "", nil)
	payload := encodeRevert(t, "Error(string)", abi.Arguments{{Type: str}}, "not a token")
	fake := &decimalsMulticall{results: []CallResult{{Success: false, ReturnData: payload}}}
	d := &Decimals{chain: fake, cache: map[common.Address]int{}}
	token := common.HexToAddress("0x1")

	_, err := d.Get(t.Context(), token)
	if err == nil || err.Error() != `erc20.decimals() reverted for `+token.Hex()+`: "not a token"` {
		t.Fatalf("Get err = %v", err)
	}
	if len(fake.calls) != 1 || !fake.calls[0].AllowFailure {
		t.Fatalf("decimals() must allow failure so the revert payload survives: %+v", fake.calls)
	}

	uint8Type, _ := abi.NewType("uint8", "", nil)
	ok, _ := abi.Arguments{{Type: uint8Type}}.Pack(uint8(6))
	fake.results = []CallResult{{Success: true, ReturnData: ok}}
	if got, err := d.Get(t.Context(), token); err != nil || got != 6 {
		t.Fatalf("Get = %d, %v; want 6", got, err)
	}
}

func TestDecimalsLookupManyRetainsTokenFailuresAndRetriesOnlyMissing(t *testing.T) {
	good, bad, cached := common.HexToAddress("0x1"), common.HexToAddress("0x2"), common.HexToAddress("0x3")
	str, _ := abi.NewType("string", "", nil)
	payload := encodeRevert(t, "Error(string)", abi.Arguments{{Type: str}}, "not a token")
	for _, tc := range []struct {
		name   string
		failed CallResult
		want   string
	}{
		{"revert", CallResult{ReturnData: payload}, `"not a token"`},
		{"malformed", CallResult{Success: true, ReturnData: []byte{0xff}}, "unpack decimals"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &decimalsMulticall{results: []CallResult{{Success: true, ReturnData: make([]byte, 32)}, tc.failed}}
			d := &Decimals{chain: fake, cache: map[common.Address]int{cached: 18}}
			tokens := []common.Address{cached, good, bad, good, bad}
			out, err := d.LookupMany(t.Context(), tokens)
			if err != nil || len(out) != 3 || out[good].Err != nil || out[good].Value != 0 || out[cached].Value != 18 ||
				out[bad].Err == nil || !strings.Contains(out[bad].Err.Error(), tc.want) {
				t.Fatalf("lookup: %+v, %v", out, err)
			}
			if fake.batches != 1 || len(fake.calls) != 2 || fake.calls[0].Target != good || fake.calls[1].Target != bad ||
				!fake.calls[0].AllowFailure || !fake.calls[1].AllowFailure {
				t.Fatalf("unexpected initial calls: %+v", fake.calls)
			}
			fake.results = []CallResult{{Success: true, ReturnData: common.LeftPadBytes([]byte{6}, 32)}}
			out, err = d.LookupMany(t.Context(), tokens)
			if err != nil || out[bad].Err != nil || out[bad].Value != 6 || fake.batches != 2 || len(fake.calls) != 1 || fake.calls[0].Target != bad {
				t.Fatalf("retry: %+v, %v; calls %+v", out, err, fake.calls)
			}
			if _, err = d.LookupMany(t.Context(), tokens); err != nil || fake.batches != 2 {
				t.Fatalf("warm lookup: %v, %d batches", err, fake.batches)
			}
		})
	}
}

func TestDecimalsBatchFailurePolicy(t *testing.T) {
	tokens := []common.Address{common.HexToAddress("0x1"), common.HexToAddress("0x2")}
	valid := CallResult{Success: true, ReturnData: common.LeftPadBytes([]byte{6}, 32)}
	transport := errors.New("RPC unavailable")
	for _, tc := range []struct {
		name         string
		results      []CallResult
		err          error
		legacyCount  int
		strictReason string
	}{
		{"truncated", []CallResult{valid}, nil, 1, "1 results, want 2"},
		{"extra", []CallResult{valid, valid, valid}, nil, 2, "3 results, want 2"},
		{"transport", nil, transport, 0, "RPC unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &decimalsMulticall{results: tc.results, err: tc.err}
			d := &Decimals{chain: fake, cache: map[common.Address]int{}}
			got, err := d.LookupMany(t.Context(), tokens)
			if err == nil || !strings.Contains(err.Error(), tc.strictReason) || got != nil || len(d.cache) != 0 {
				t.Fatalf("strict lookup %+v, %v; cache %+v", got, err, d.cache)
			}
			optional, err := d.GetMany(t.Context(), tokens)
			if !errors.Is(err, tc.err) || len(optional) != tc.legacyCount || fake.batches != 2 {
				t.Fatalf("optional lookup %+v, %v; %d attempts", optional, err, fake.batches)
			}
		})
	}
}
