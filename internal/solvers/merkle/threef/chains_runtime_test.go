package threef

import (
	"context"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"

	"github.com/symbioticfi/vault-solver/internal/txmanager"
)

// fakeEthereum is Ethereum as a remote chain's runtime reads it: calls, the head and burn logs.
type fakeEthereum struct {
	*fakeChain
	*fakeLogs
}

type runtimeFixture struct {
	ethereum fakeEthereum
	remote   *fakeChain
	api      *fakeAttestations
	cfg      chainConfig
	fund     fundRecipe
	mint     mintRecipe

	domain uint64 // what the remote MessageTransmitter says it is
	used   uint64 // usedNonces of the real burn on the remote chain
	mu     sync.Mutex
	sent   []txmanager.Request
}

var (
	runtimeAccount     = common.HexToAddress("0xacc0")
	runtimeMessenger   = common.HexToAddress("0x28b5")
	runtimeRemote      = common.HexToAddress("0x28b6")
	runtimeTransmitter = common.HexToAddress("0x81d4")
	runtimeAsset       = common.HexToAddress("0x8335")
)

func addressWord(a common.Address) []byte { return common.LeftPadBytes(a.Bytes(), 32) }

func newRuntimeFixture(t *testing.T) *runtimeFixture {
	t.Helper()
	f := &runtimeFixture{
		ethereum: fakeEthereum{&fakeChain{t: t, block: big.NewInt(200)}, &fakeLogs{}},
		remote:   &fakeChain{t: t, block: big.NewInt(9000)},
		api:      &fakeAttestations{messages: map[common.Hash][]attestedMessage{}},
		cfg:      chainConfig{ChainID: 8453, Manager: realManager.Hex(), burnScanWindow: 20 * time.Minute},
		fund:     fundRecipe{TokenMessenger: runtimeMessenger, Domain: 6},
		mint:     mintRecipe{FundingAsset: runtimeAsset},
		domain:   6,
	}
	// Startup reads carry no block; the pinned reads of a pass are checked in observe's tests.
	f.ethereum.block, f.remote.block = nil, nil
	ethTransmitter := common.HexToAddress("0x81d3")
	f.ethereum.on(runtimeMessenger, tokenMessengerBinding.PackLocalMessageTransmitter(), func(ethereum.CallMsg) ([]byte, error) { return addressWord(ethTransmitter), nil })
	f.ethereum.on(ethTransmitter, transmitterBinding.PackLocalDomain(), func(ethereum.CallMsg) ([]byte, error) { return word(0), nil })
	f.ethereum.on(runtimeMessenger, tokenMessengerBinding.PackRemoteTokenMessengers(6), func(ethereum.CallMsg) ([]byte, error) { return addressWord(runtimeRemote), nil })
	alias := l2Alias(runtimeAccount)
	f.remote.on(realManager, accessManagerBinding.PackADMINROLE(), func(ethereum.CallMsg) ([]byte, error) { return word(0), nil })
	f.remote.on(realManager, accessManagerBinding.PackHasRole(0, alias), func(ethereum.CallMsg) ([]byte, error) { return append(word(1), word(0)...), nil })
	f.remote.on(runtimeRemote, tokenMessengerBinding.PackLocalMessageTransmitter(), func(ethereum.CallMsg) ([]byte, error) { return addressWord(runtimeTransmitter), nil })
	f.remote.on(runtimeTransmitter, transmitterBinding.PackLocalDomain(), func(ethereum.CallMsg) ([]byte, error) { return word(f.domain), nil })
	f.remote.on(runtimeTransmitter, transmitterBinding.PackUsedNonces(realNonce), func(ethereum.CallMsg) ([]byte, error) { return word(f.used), nil })
	f.remote.on(runtimeAsset, tokenABI.PackBalanceOf(realManager), func(ethereum.CallMsg) ([]byte, error) { return word(1000), nil })
	return f
}

func (f *runtimeFixture) open(t *testing.T) (*remoteChain, error) {
	t.Helper()
	return newRemoteChain(t.Context(), f.cfg, runtimeAccount, f.fund, f.mint, f.ethereum, f.remote, f.api, func(_ context.Context, request txmanager.Request) txmanager.Result {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.sent = append(f.sent, request)
		return txmanager.Result{Outcome: txmanager.OutcomeConfirmed}
	})
}

func TestRemoteChainStartupChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*runtimeFixture)
		want   string
	}{
		"the recipes' chain":  {func(*runtimeFixture) {}, ""},
		"another CCTP domain": {func(f *runtimeFixture) { f.domain = 3 }, "is CCTP domain 3, but the fund recipe burns towards domain 6"},
		"no messenger registered for the domain": {func(f *runtimeFixture) {
			f.ethereum.on(runtimeMessenger, tokenMessengerBinding.PackRemoteTokenMessengers(6), func(ethereum.CallMsg) ([]byte, error) { return word(0), nil })
		}, "for domain 6, not a contract address"},
		"a manager the account does not control": {func(f *runtimeFixture) {
			f.remote.on(realManager, accessManagerBinding.PackHasRole(0, common.Address{}), func(ethereum.CallMsg) ([]byte, error) { return append(word(0), word(0)...), nil })
		}, "is not an immediate admin"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRuntimeFixture(t)
			tc.change(f)
			remote, err := f.open(t)
			if tc.want == "" {
				if err != nil || remote.transmitter != runtimeTransmitter || remote.asset != runtimeAsset || remote.transit.destinationDomain != 6 || remote.transit.sourceDomain != 0 {
					t.Fatalf("remote = %+v err %v", remote, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

func TestRemoteChainObserve(t *testing.T) {
	f := newRuntimeFixture(t)
	remote, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	// From here every read of a pass must be at that pass's pinned block of the remote chain.
	f.ethereum.block, f.remote.block = big.NewInt(200), big.NewInt(9000)
	burned := burnLog(t, 150, runtimeAccount, realManager, 6, 749291445)
	burned.TxHash = realBurnTx
	f.ethereum.logs = []types.Log{
		burnLog(t, 90, runtimeAccount, realManager, 6, 5), // older than the 20-minute window of 100 blocks
		burned,
	}

	cash, block, err := remote.observe(t.Context())
	if err != nil || cash.Manager.Int64() != 1000 || cash.Transit.Int64() != 749291445 || cash.Committed.Sign() != 0 || block.Int64() != 9000 {
		t.Fatalf("not attested: cash %+v block %v err %v", cash, block, err)
	}
	if q := f.ethereum.queries[0]; q.FromBlock.Uint64() != 100 || q.ToBlock.Uint64() != 200 {
		t.Fatalf("first scan covered %v..%v, want the window 100..200", q.FromBlock, q.ToBlock)
	}

	// Circle attests: the burn still counts as in transit and its delivery is sent on the chain.
	f.api.messages[realBurnTx] = []attestedMessage{{Message: common.FromHex(realMessage), Attestation: []byte{1}, Complete: true}}
	f.ethereum.block = big.NewInt(210)
	cash, _, err = remote.observe(t.Context())
	remote.relayer.wait()
	if err != nil || cash.Transit.Int64() != 749291445 || len(f.sent) != 1 || f.sent[0].To != runtimeTransmitter {
		t.Fatalf("attested: cash %+v sent %+v err %v", cash, f.sent, err)
	}
	if q := f.ethereum.queries[len(f.ethereum.queries)-1]; q.FromBlock.Uint64() != 200-burnRescanDepth || q.ToBlock.Uint64() != 210 {
		t.Fatalf("later scan covered %v..%v, want the last %d blocks again", q.FromBlock, q.ToBlock, burnRescanDepth)
	}

	// Delivered: the amount is in the manager's balance now, and the burn is forgotten.
	f.used = 1
	cash, _, err = remote.observe(t.Context())
	remote.relayer.wait()
	if err != nil || cash.Transit.Sign() != 0 || len(remote.transit.burns) != 0 || len(f.sent) != 1 {
		t.Fatalf("delivered: cash %+v tracked %d sent %d err %v", cash, len(remote.transit.burns), len(f.sent), err)
	}
}

func TestRemoteChainObserveInSimulateMode(t *testing.T) {
	f := newRuntimeFixture(t)
	remote, err := newRemoteChain(t.Context(), f.cfg, runtimeAccount, f.fund, f.mint, f.ethereum, f.remote, f.api, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.ethereum.block, f.remote.block = big.NewInt(200), big.NewInt(9000)
	burned := burnLog(t, 150, runtimeAccount, realManager, 6, 749291445)
	burned.TxHash = realBurnTx
	f.ethereum.logs = []types.Log{burned}
	f.api.messages[realBurnTx] = []attestedMessage{{Message: common.FromHex(realMessage), Attestation: []byte{1}, Complete: true}}
	cash, _, err := remote.observe(t.Context())
	if err != nil || cash.Transit.Int64() != 749291445 || remote.relayer != nil {
		t.Fatalf("simulate mode: cash %+v relayer %v err %v", cash, remote.relayer, err)
	}
}

// A burn whose block is reorganised out before it is final must stop counting as in transit.
func TestRemoteChainObserveDropsReorganisedBurn(t *testing.T) {
	f := newRuntimeFixture(t)
	remote, err := f.open(t)
	if err != nil {
		t.Fatal(err)
	}
	f.ethereum.block, f.remote.block = big.NewInt(200), big.NewInt(9000)
	f.ethereum.logs = []types.Log{burnLog(t, 195, runtimeAccount, realManager, 6, 700)}
	if cash, _, err := remote.observe(t.Context()); err != nil || cash.Transit.Int64() != 700 {
		t.Fatalf("cash %+v err %v", cash, err)
	}
	f.ethereum.logs = nil
	if cash, _, err := remote.observe(t.Context()); err != nil || cash.Transit.Sign() != 0 {
		t.Fatalf("after the reorg: cash %+v err %v", cash, err)
	}
	// A failed scan leaves the amount unknown rather than zero.
	f.ethereum.err = context.DeadlineExceeded
	if _, _, err := remote.observe(t.Context()); err == nil {
		t.Fatal("a failed burn scan passed as nothing in transit")
	}
}
