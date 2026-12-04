package threef

import (
	"context"
	"math/big"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/bindings/cctp/messagetransmitter"
	"github.com/symbioticfi/vault-solver/api/bindings/cctp/tokenmessenger"
	"github.com/symbioticfi/vault-solver/api/bindings/opstack/portal"
)

var (
	tokenMessengerBinding = tokenmessenger.NewTokenMessengerV2()
	transmitterBinding    = messagetransmitter.NewMessageTransmitterV2()
	portalBinding         = portal.NewOptimismPortal()
)

// logScanChunk bounds one eth_getLogs range; public RPCs reject wide ranges.
const logScanChunk = 5_000

// logReader is the Ethereum log access the scans need.
type logReader interface {
	FilterLogs(ctx context.Context, query ethereum.FilterQuery) ([]types.Log, error)
}

func addressTopic(a common.Address) common.Hash { return common.BytesToHash(a.Bytes()) }

// filterLogs reads [from, to] in bounded chunks. A failed chunk fails the whole scan: a gap would
// hide a burn or a deposit.
func filterLogs(ctx context.Context, logs logReader, query ethereum.FilterQuery, from, to uint64) ([]types.Log, error) {
	var found []types.Log
	for start := from; start <= to; start += logScanChunk {
		end := min(start+logScanChunk-1, to)
		query.FromBlock, query.ToBlock = new(big.Int).SetUint64(start), new(big.Int).SetUint64(end)
		chunk, err := logs.FilterLogs(ctx, query)
		if err != nil {
			return nil, errors.Errorf("logs of blocks %d to %d: %w", start, end, err)
		}
		found = append(found, chunk...)
	}
	return found, nil
}

// scanBurns brings t in line with the account's CCTP burns towards t's manager in Ethereum blocks
// [from, to]; see transit.sync.
func scanBurns(ctx context.Context, logs logReader, tokenMessenger, account, token common.Address, from, to uint64, t *transit) error {
	event := tokenMessengerBinding.GetABI().Events[tokenmessenger.TokenMessengerV2DepositForBurnEventName]
	// Indexed: burn token, depositor, finality threshold.
	var tokens []common.Hash
	if token != (common.Address{}) {
		tokens = []common.Hash{addressTopic(token)}
	}
	found, err := filterLogs(ctx, logs, ethereum.FilterQuery{Addresses: []common.Address{tokenMessenger}, Topics: [][]common.Hash{{event.ID}, tokens, {addressTopic(account)}}}, from, to)
	if err != nil {
		return errors.Errorf("scan CCTP burns: %w", err)
	}
	var burns []burn
	for i := range found {
		if found[i].Removed {
			continue
		}
		burned, err := tokenMessengerBinding.UnpackDepositForBurnEvent(&found[i])
		if err != nil {
			return errors.Errorf("decode CCTP burn in %s: %w", found[i].TxHash.Hex(), err)
		}
		recipient := common.BytesToAddress(burned.MintRecipient[:])
		if burned.Depositor != account || token != (common.Address{}) && burned.BurnToken != token || burned.DestinationDomain != t.destinationDomain || addressTopic(recipient) != burned.MintRecipient || recipient != t.manager {
			continue
		}
		burns = append(burns, burn{TxHash: found[i].TxHash, LogIndex: found[i].Index, Block: found[i].BlockNumber, Amount: burned.Amount})
	}
	t.sync(from, burns)
	return nil
}

// scanDeposits lists the portal deposits from one L2 sender to one L2 target in Ethereum blocks
// [from, to]. sender is the L2 sender: the alias when the depositor is a contract.
func scanDeposits(ctx context.Context, logs logReader, portalAddress, sender, target common.Address, from, to uint64) ([]portalDeposit, error) {
	event := portalBinding.GetABI().Events[portal.OptimismPortalTransactionDepositedEventName]
	found, err := filterLogs(ctx, logs, ethereum.FilterQuery{Addresses: []common.Address{portalAddress}, Topics: [][]common.Hash{{event.ID}, {addressTopic(sender)}, {addressTopic(target)}}}, from, to)
	if err != nil {
		return nil, errors.Errorf("scan portal deposits: %w", err)
	}
	deposits := make([]portalDeposit, 0, len(found))
	for i := range found {
		if found[i].Removed {
			continue
		}
		deposited, err := portalBinding.UnpackTransactionDepositedEvent(&found[i])
		if err != nil {
			return nil, errors.Errorf("decode portal deposit in %s: %w", found[i].TxHash.Hex(), err)
		}
		if deposited.Version == nil || deposited.Version.Sign() != 0 {
			return nil, errors.Errorf("portal deposit in %s has version %v; only version 0 is understood", found[i].TxHash.Hex(), deposited.Version)
		}
		deposit, err := decodeDeposit(found[i].BlockHash, found[i].Index, deposited.From, deposited.To, deposited.OpaqueData)
		if err != nil {
			return nil, err
		}
		deposits = append(deposits, deposit)
	}
	return deposits, nil
}

// receiptReader reads receipts on the chain the deposits land on.
type receiptReader interface {
	TransactionReceipt(ctx context.Context, hash common.Hash) (*types.Receipt, error)
}

// unlanded keeps the deposits that have no receipt on their chain yet. A deposit lands a few minutes
// after its Ethereum transaction, and until then that chain's state does not show it.
func unlanded(ctx context.Context, deposits []portalDeposit, receipts receiptReader) ([]portalDeposit, error) {
	var pending []portalDeposit
	for _, deposit := range deposits {
		_, err := receipts.TransactionReceipt(ctx, deposit.L2Hash)
		switch {
		case errors.Is(err, ethereum.NotFound):
			pending = append(pending, deposit)
		case err != nil:
			return nil, errors.Errorf("receipt of deposit %s: %w", deposit.L2Hash.Hex(), err)
		}
	}
	return pending, nil
}
