package threef

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// fakeChain answers reads by target and calldata prefix, at one expected block.
type fakeChain struct {
	fakeReceipts

	t       *testing.T
	block   *big.Int
	answers map[common.Address]map[[4]byte]func(msg ethereum.CallMsg) ([]byte, error)
	code    map[common.Address][]byte
}

func (f *fakeChain) on(target common.Address, call []byte, answer func(msg ethereum.CallMsg) ([]byte, error)) {
	if f.answers == nil {
		f.answers = make(map[common.Address]map[[4]byte]func(ethereum.CallMsg) ([]byte, error))
	}
	if f.answers[target] == nil {
		f.answers[target] = make(map[[4]byte]func(ethereum.CallMsg) ([]byte, error))
	}
	f.answers[target][[4]byte(call[:4])] = answer
}

func (f *fakeChain) CallContract(_ context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
	if f.block != nil && (block == nil || block.Cmp(f.block) != 0) {
		f.t.Errorf("read at block %v, want the pinned %v", block, f.block)
	}
	if answer := f.answers[*msg.To][[4]byte(msg.Data[:4])]; answer != nil {
		return answer(msg)
	}
	return nil, errors.New("unexpected read")
}

func (f *fakeChain) HeaderByNumber(context.Context, *big.Int) (*types.Header, error) {
	return &types.Header{Number: f.block}, nil
}

func (f *fakeChain) CodeAt(_ context.Context, account common.Address, _ *big.Int) ([]byte, error) {
	return f.code[account], nil
}

func word(n uint64) []byte { return common.BigToHash(new(big.Int).SetUint64(n)).Bytes() }

func TestVerifyManagerControl(t *testing.T) {
	manager, account := common.HexToAddress("0x3a3a"), common.HexToAddress("0x1234")
	alias := l2Alias(account)
	for _, tc := range []struct {
		name          string
		member, delay uint64
		code          []byte
		wantErr       bool
	}{
		{"immediate admin", 1, 0, nil, false},
		{"not a member", 0, 0, nil, true},
		{"delayed admin", 1, 60, nil, true},
		{"code at the alias", 1, 0, []byte{0x60}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain := &fakeChain{t: t, block: big.NewInt(9), code: map[common.Address][]byte{alias: tc.code}}
			chain.on(manager, accessManagerBinding.PackADMINROLE(), func(ethereum.CallMsg) ([]byte, error) { return word(0), nil })
			chain.on(manager, accessManagerBinding.PackHasRole(0, alias), func(msg ethereum.CallMsg) ([]byte, error) {
				if !bytes.Equal(msg.Data, accessManagerBinding.PackHasRole(0, alias)) {
					t.Errorf("role asked for the wrong holder")
				}
				return append(word(tc.member), word(tc.delay)...), nil
			})
			if err := verifyManagerControl(t.Context(), chain, chain.block, manager, account); (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %t", err, tc.wantErr)
			}
		})
	}
}

func TestTransmitterDomainAndUsedNonce(t *testing.T) {
	messenger, transmitter := common.HexToAddress("0x28b5"), common.HexToAddress("0x81d4")
	chain := &fakeChain{t: t, block: big.NewInt(9)}
	chain.on(messenger, tokenMessengerBinding.PackLocalMessageTransmitter(), func(ethereum.CallMsg) ([]byte, error) {
		return common.LeftPadBytes(transmitter.Bytes(), 32), nil
	})
	chain.on(transmitter, transmitterBinding.PackLocalDomain(), func(ethereum.CallMsg) ([]byte, error) { return word(6), nil })
	used := uint64(0)
	chain.on(transmitter, transmitterBinding.PackUsedNonces(realNonce), func(msg ethereum.CallMsg) ([]byte, error) {
		if !bytes.Equal(msg.Data, transmitterBinding.PackUsedNonces(realNonce)) {
			t.Errorf("usedNonces asked for the wrong nonce")
		}
		return word(used), nil
	})
	got, domain, err := transmitterDomain(t.Context(), chain, chain.block, messenger)
	if err != nil || got != transmitter || domain != 6 {
		t.Fatalf("transmitter %s domain %d err %v", got.Hex(), domain, err)
	}
	for _, want := range []bool{false, true} {
		if want {
			used = 1
		}
		if delivered, err := usedNonce(t.Context(), chain, chain.block, transmitter, realNonce); err != nil || delivered != want {
			t.Fatalf("used = %t err %v, want %t", delivered, err, want)
		}
	}
}

type revertError struct{ data string }

func (revertError) Error() string    { return "execution reverted" }
func (revertError) ErrorCode() int   { return 3 }
func (r revertError) ErrorData() any { return r.data }

func TestEligibleOnChain(t *testing.T) {
	manager, request := common.HexToAddress("0x3a3a"), common.HexToAddress("0x5555")
	market := mintMarket{Policy: common.HexToAddress("0x4444")}
	for _, tc := range []struct {
		name         string
		err          error
		wantEligible bool
		wantVerdict  bool
	}{
		{"policy accepts", nil, true, false},
		{"policy reverts", revertError{"0x08c379a0"}, false, true},
		{"rpc failure is not a verdict", errors.New("rpc down"), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain := &fakeChain{t: t, block: big.NewInt(9)}
			chain.on(market.Policy, policyABI.PackConsume(request, big.NewInt(1), big.NewInt(1)), func(msg ethereum.CallMsg) ([]byte, error) {
				if msg.From != manager {
					t.Errorf("consume simulated from %s, want the manager", msg.From.Hex())
				}
				return nil, tc.err
			})
			err := eligibleOnChain(t.Context(), chain, chain.block, manager, market, request, big.NewInt(19000))
			if (err == nil) != tc.wantEligible || errors.Is(err, errIneligible) != tc.wantVerdict {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
