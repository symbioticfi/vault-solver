// Package permittest provides a verified Executor fixture for native and Merkle fills.
package permittest

import (
	"context"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/chain"
	"github.com/symbioticfi/vault-solver/internal/signer"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/permit"
)

// Ordinary models the private endpoint returning an explicit null.
type Ordinary struct{}

func (Ordinary) Initialize(context.Context) error                               { return nil }
func (Ordinary) Resolve(context.Context, string) (*permit.Authorization, error) { return nil, nil }

type keeper struct {
	signer.Signer

	reactor common.Address
}

func (keeper) Address() common.Address { return common.HexToAddress("0x551") }

func (k keeper) Multicall(_ context.Context, calls []chain.Call) ([]chain.CallResult, error) {
	results := make([]chain.CallResult, len(calls))
	results[0].ReturnData = executor.ExecutorNotCallerErrorID().Bytes()[:4]
	results[1].ReturnData = executor.ExecutorNotCallerErrorID().Bytes()[:4]
	results[2] = chain.CallResult{Success: true, ReturnData: common.LeftPadBytes(k.reactor.Bytes(), 32)}
	results[3] = chain.CallResult{Success: true, ReturnData: common.LeftPadBytes(k.Address().Bytes(), 32)}
	return results, nil
}

func New(t *testing.T, backend string, filler, reactor common.Address) *permit.Client {
	t.Helper()
	k := keeper{reactor: reactor}
	client, err := permit.New(reactor, backend, filler, k, k)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	return client
}
