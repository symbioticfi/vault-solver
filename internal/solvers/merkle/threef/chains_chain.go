package threef

import (
	"context"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	vschain "github.com/symbioticfi/vault-solver/internal/chain"
)

// chainReads is what the solver reads from another chain.
type chainReads interface {
	provider.Reader
	receiptReader
	HeaderByNumber(ctx context.Context, number *big.Int) (*types.Header, error)
	CodeAt(ctx context.Context, account common.Address, block *big.Int) ([]byte, error)
}

// verifyManagerControl checks the account really controls the manager on the other chain: its
// portal alias holds the manager's admin role with no execution delay, and nothing is deployed at
// the alias that could act as it.
func verifyManagerControl(ctx context.Context, chain chainReads, block *big.Int, manager, account common.Address) error {
	alias := l2Alias(account)
	raw, err := chain.CallContract(ctx, ethereum.CallMsg{To: &manager, Data: accessManagerBinding.PackADMINROLE()}, block)
	if err != nil {
		return errors.Errorf("manager %s admin role read: %w", manager.Hex(), err)
	}
	admin, err := accessManagerBinding.UnpackADMINROLE(raw)
	if err != nil {
		return errors.Errorf("manager %s admin role: %w", manager.Hex(), err)
	}
	if raw, err = chain.CallContract(ctx, ethereum.CallMsg{To: &manager, Data: accessManagerBinding.PackHasRole(admin, alias)}, block); err != nil {
		return errors.Errorf("manager %s role read for alias %s: %w", manager.Hex(), alias.Hex(), err)
	}
	role, err := accessManagerBinding.UnpackHasRole(raw)
	if err != nil {
		return errors.Errorf("manager %s role of alias %s: %w", manager.Hex(), alias.Hex(), err)
	}
	if !role.IsMember || role.ExecutionDelay != 0 {
		return errors.Errorf("alias %s of account %s is not an immediate admin of manager %s (member %t, delay %d)", alias.Hex(), account.Hex(), manager.Hex(), role.IsMember, role.ExecutionDelay)
	}
	code, err := chain.CodeAt(ctx, alias, block)
	if err != nil {
		return errors.Errorf("code read at alias %s: %w", alias.Hex(), err)
	}
	if len(code) != 0 {
		return errors.Errorf("alias %s of account %s has %d bytes of code on the other chain", alias.Hex(), account.Hex(), len(code))
	}
	return nil
}

// transmitterDomain reads the MessageTransmitter behind a TokenMessenger and its CCTP domain.
func transmitterDomain(ctx context.Context, chain provider.Reader, block *big.Int, tokenMessenger common.Address) (common.Address, uint32, error) {
	raw, err := chain.CallContract(ctx, ethereum.CallMsg{To: &tokenMessenger, Data: tokenMessengerBinding.PackLocalMessageTransmitter()}, block)
	if err != nil {
		return common.Address{}, 0, errors.Errorf("TokenMessenger %s transmitter read: %w", tokenMessenger.Hex(), err)
	}
	transmitter, err := tokenMessengerBinding.UnpackLocalMessageTransmitter(raw)
	if err != nil || transmitter == (common.Address{}) {
		return common.Address{}, 0, errors.Errorf("TokenMessenger %s transmitter %s: %v", tokenMessenger.Hex(), transmitter.Hex(), err)
	}
	domain, err := localDomain(ctx, chain, block, transmitter)
	return transmitter, domain, err
}

func localDomain(ctx context.Context, chain provider.Reader, block *big.Int, transmitter common.Address) (uint32, error) {
	raw, err := chain.CallContract(ctx, ethereum.CallMsg{To: &transmitter, Data: transmitterBinding.PackLocalDomain()}, block)
	if err != nil {
		return 0, errors.Errorf("MessageTransmitter %s domain read: %w", transmitter.Hex(), err)
	}
	domain, err := transmitterBinding.UnpackLocalDomain(raw)
	if err != nil {
		return 0, errors.Errorf("MessageTransmitter %s domain: %w", transmitter.Hex(), err)
	}
	return domain, nil
}

// usedNonce reports whether a CCTP message was delivered on the chain as of block.
func usedNonce(ctx context.Context, chain provider.Reader, block *big.Int, transmitter common.Address, nonce common.Hash) (bool, error) {
	raw, err := chain.CallContract(ctx, ethereum.CallMsg{To: &transmitter, Data: transmitterBinding.PackUsedNonces(nonce)}, block)
	if err != nil {
		return false, err
	}
	used, err := transmitterBinding.UnpackUsedNonces(raw)
	if err != nil {
		return false, err
	}
	return used.Sign() != 0, nil
}

// eligibleOnChain asks the policy on the other chain whether the manager may mint this request: a
// read-only consume of one unit from the manager. Success means the policy knows the request and
// its pair has budget. The Ethereum check through the account capability does not apply there: the
// manager is not a MerkleAccount.
func eligibleOnChain(ctx context.Context, chain provider.Reader, block *big.Int, manager common.Address, market mintMarket, request common.Address, minimum *big.Int) error {
	principal := big.NewInt(1)
	_, err := chain.CallContract(ctx, ethereum.CallMsg{From: manager, To: &market.Policy, Data: policyABI.PackConsume(request, principal, minimumReturn(principal, minimum))}, block)
	if err == nil {
		return nil
	}
	// Only a revert carrying data is the policy's verdict; anything else fails the pass.
	var reverted rpc.DataError
	if errors.As(err, &reverted) && reverted.ErrorData() != nil {
		detail := fmt.Sprintf("undecodable revert data %v", reverted.ErrorData())
		if payload, _ := vschain.RevertData(err); payload != nil {
			detail = reverts.Describe(payload)
		}
		return errors.Errorf("%w: policy consume for request %s reverted: %s", errIneligible, request.Hex(), detail)
	}
	return readFailure("eligibility read for request "+request.Hex(), err)
}
