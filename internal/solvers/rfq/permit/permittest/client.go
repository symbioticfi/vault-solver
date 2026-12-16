// Package permittest provides a verified Executor fixture for native and Merkle fills.
package permittest

import (
	"context"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/vault-solver/internal/chain"
	"github.com/symbioticfi/vault-solver/internal/signer"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/permit"
)

type executor struct {
	signer.Signer

	reactor common.Address
}

func (executor) Address() common.Address { return common.HexToAddress("0x551") }

func (e executor) Multicall(_ context.Context, calls []chain.Call) ([]chain.CallResult, error) {
	results := make([]chain.CallResult, len(calls))
	for i, value := range []common.Address{common.HexToAddress("0x1"), e.reactor, e.Address()} {
		if i < len(results) {
			results[i] = chain.CallResult{Success: true, ReturnData: common.LeftPadBytes(value.Bytes(), 32)}
		}
	}
	return results, nil
}

func New(t *testing.T, backend string, filler, reactor common.Address, enabled bool) *permit.Client {
	t.Helper()
	e := executor{reactor: reactor}
	client, err := permit.New(permit.Settings{SupportsPermit: enabled}, backend, filler, e, e)
	if err != nil {
		t.Fatal(err)
	}
	if explicit, err := client.Initialize(t.Context()); err != nil || !explicit {
		t.Fatalf("executor probe: explicit %t, err %v", explicit, err)
	}
	return client
}
