//go:build integration

package testutil

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/go-errors/errors"
)

type Bundle struct {
	Block        hexutil.Uint64  `json:"blockNumber"`
	Transactions []hexutil.Bytes `json:"txs"`
}

type bundleRelay struct {
	anvil    *ethclient.Client
	accepted chan<- Bundle
}

func (r bundleRelay) SendBundle(ctx context.Context, bundle Bundle) (common.Hash, error) {
	if len(bundle.Transactions) == 0 {
		return common.Hash{}, errors.New("empty test bundle")
	}
	for _, raw := range bundle.Transactions {
		var tx types.Transaction
		if err := tx.UnmarshalBinary(raw); err != nil {
			return common.Hash{}, err
		}
		if err := r.anvil.SendTransaction(ctx, &tx); err != nil {
			return common.Hash{}, err
		}
	}
	if r.accepted == nil {
		return common.Hash{1}, nil
	}
	select {
	case r.accepted <- bundle:
		return common.Hash{1}, nil
	case <-ctx.Done():
		return common.Hash{}, ctx.Err()
	}
}

// BundleRelay records accepted bundles and submits their bytes to local Anvil.
func BundleRelay(t *testing.T, client *ethclient.Client, accepted chan<- Bundle) string {
	t.Helper()
	relay := rpc.NewServer()
	if err := relay.RegisterName("eth", bundleRelay{client, accepted}); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(relay)
	t.Cleanup(relay.Stop)
	t.Cleanup(server.Close)
	return server.URL
}

func ReceivedBundle(t *testing.T, accepted <-chan Bundle, timeout time.Duration) Bundle {
	t.Helper()
	select {
	case bundle := <-accepted:
		return bundle
	case <-time.After(timeout):
		t.Fatal("mock builder did not receive a bundle")
		return Bundle{}
	}
}
