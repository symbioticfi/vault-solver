package threef

import (
	"context"
	"encoding/binary"
	"errors"
	"math/big"
	"slices"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/symbioticfi/vault-solver/api/bindings/cctp/tokenmessenger"
	"github.com/symbioticfi/vault-solver/api/bindings/opstack/portal"
)

type fakeLogs struct {
	logs    []types.Log
	queries []ethereum.FilterQuery
	err     error
}

func (f *fakeLogs) FilterLogs(_ context.Context, query ethereum.FilterQuery) ([]types.Log, error) {
	f.queries = append(f.queries, query)
	if f.err != nil {
		return nil, f.err
	}
	var found []types.Log
	for _, log := range f.logs {
		if log.BlockNumber >= query.FromBlock.Uint64() && log.BlockNumber <= query.ToBlock.Uint64() {
			found = append(found, log)
		}
	}
	return found, nil
}

func burnLog(t *testing.T, block uint64, depositor, recipient common.Address, domain uint32, amount int64) types.Log {
	t.Helper()
	event := tokenMessengerBinding.GetABI().Events[tokenmessenger.TokenMessengerV2DepositForBurnEventName]
	data, err := event.Inputs.NonIndexed().Pack(big.NewInt(amount), [32]byte(addressTopic(recipient)), domain, [32]byte{}, [32]byte{}, new(big.Int), []byte{})
	if err != nil {
		t.Fatal(err)
	}
	return types.Log{BlockNumber: block, TxHash: common.BigToHash(big.NewInt(int64(block))), Index: 3, Data: data,
		Topics: []common.Hash{event.ID, addressTopic(common.HexToAddress("0xa0b8")), addressTopic(depositor), common.BigToHash(big.NewInt(2000))}}
}

func TestScanBurnsKeepsOnlyThisManagersBurns(t *testing.T) {
	account, manager := common.HexToAddress("0xacc0"), common.HexToAddress("0x3a3a")
	logs := &fakeLogs{logs: []types.Log{
		burnLog(t, 10, account, manager, 6, 100),
		burnLog(t, 11, account, common.HexToAddress("0x0bad"), 6, 200), // another recipient
		burnLog(t, 12, account, manager, 3, 300),                       // another chain
		burnLog(t, 6000, account, manager, 6, 400),                     // second chunk
	}}
	tr := newTransit(manager, 0, 6)
	if err := scanBurns(t.Context(), logs, common.HexToAddress("0x28b5"), account, common.Address{}, 1, 7000, tr); err != nil {
		t.Fatal(err)
	}
	total := new(big.Int)
	for _, b := range tr.burns {
		total.Add(total, b.Amount)
	}
	if len(tr.burns) != 2 || total.Int64() != 500 || len(logs.queries) != 2 {
		t.Fatalf("burns %d total %s queries %d", len(tr.burns), total, len(logs.queries))
	}
	if q := logs.queries[0]; q.Topics[2][0] != addressTopic(account) || q.FromBlock.Uint64() != 1 || q.ToBlock.Uint64() != logScanChunk {
		t.Fatalf("query = %+v", q)
	}
	logs.err = errors.New("rpc down")
	if err := scanBurns(t.Context(), logs, common.HexToAddress("0x28b5"), account, common.Address{}, 1, 10, tr); err == nil {
		t.Fatal("a failed log read passed as an empty scan")
	}
}

type fakeReceipts map[common.Hash]error

func (f fakeReceipts) TransactionReceipt(_ context.Context, hash common.Hash) (*types.Receipt, error) {
	if err, known := f[hash]; known {
		return nil, err
	}
	return &types.Receipt{Status: types.ReceiptStatusSuccessful}, nil
}

func TestScanDepositsAndUnlanded(t *testing.T) {
	signer, transmitter := common.HexToAddress("0x5160"), common.HexToAddress("0x81d4")
	// What the portal emits for a deposit of 400000 gas carrying some call.
	header := make([]byte, 73)
	binary.BigEndian.PutUint64(header[64:72], 400_000)
	opaque := slices.Concat(header, []byte{0xca, 0x11})
	event := portalBinding.GetABI().Events[portal.OptimismPortalTransactionDepositedEventName]
	data, err := event.Inputs.NonIndexed().Pack(opaque)
	if err != nil {
		t.Fatal(err)
	}
	logs := &fakeLogs{logs: []types.Log{{BlockNumber: 5, BlockHash: common.HexToHash("0x0b"), Index: 9, Data: data,
		Topics: []common.Hash{event.ID, addressTopic(signer), addressTopic(transmitter), {}}}}}

	deposits, err := scanDeposits(t.Context(), logs, common.HexToAddress("0x4904"), signer, transmitter, 1, 10)
	if err != nil || len(deposits) != 1 || deposits[0].From != signer || deposits[0].To != transmitter {
		t.Fatalf("deposits = %+v err %v", deposits, err)
	}
	if q := logs.queries[0]; q.Topics[1][0] != addressTopic(signer) || q.Topics[2][0] != addressTopic(transmitter) {
		t.Fatalf("query = %+v", q)
	}
	hash := deposits[0].L2Hash
	for _, tc := range []struct {
		name     string
		receipts fakeReceipts
		pending  int
		wantErr  bool
	}{
		{"landed", fakeReceipts{}, 0, false},
		{"not landed", fakeReceipts{hash: ethereum.NotFound}, 1, false},
		{"read failure is not treated as landed", fakeReceipts{hash: errors.New("rpc down")}, 0, true},
	} {
		pending, err := unlanded(t.Context(), deposits, tc.receipts)
		if (err != nil) != tc.wantErr || len(pending) != tc.pending {
			t.Fatalf("%s: pending %d err %v", tc.name, len(pending), err)
		}
	}
}
