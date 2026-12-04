package threef

import (
	"context"
	"encoding/binary"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
)

// CCTP v2 message layout: a 148-byte header, then the burn message body.
const (
	cctpHeaderSize = 148
	cctpBodySize   = 228 // fixed part of the burn body, before hook data
)

// cctpMessage is the part of a CCTP v2 burn message the solver acts on. It is read from the message
// bytes themselves, which are what the destination chain verifies, not from API metadata.
type cctpMessage struct {
	DestinationDomain uint32
	// Nonce is assigned by Circle; the destination MessageTransmitter marks it used on delivery.
	Nonce         common.Hash
	MintRecipient common.Address
	Amount        *big.Int
}

func parseCCTPMessage(raw []byte) (cctpMessage, error) {
	if len(raw) < cctpHeaderSize+cctpBodySize {
		return cctpMessage{}, errors.Errorf("CCTP message is %d bytes, below the %d-byte burn message", len(raw), cctpHeaderSize+cctpBodySize)
	}
	body := raw[cctpHeaderSize:]
	return cctpMessage{
		DestinationDomain: binary.BigEndian.Uint32(raw[8:12]),
		Nonce:             common.BytesToHash(raw[12:44]),
		MintRecipient:     common.BytesToAddress(body[36:68]),
		Amount:            new(big.Int).SetBytes(body[68:100]),
	}, nil
}

// attestedMessage is one message Circle lists for a burn transaction.
type attestedMessage struct {
	Message, Attestation []byte
	// Complete means Circle has attested the message and it can be delivered.
	Complete bool
}

// attestations is the Circle attestation API. Messages returns no messages, and no error, when
// Circle does not know the transaction yet. Any failure must be an error: a burn wrongly read as
// unknown stays counted as in transit after it was delivered.
type attestations interface {
	Messages(ctx context.Context, sourceDomain uint32, burnTx common.Hash) ([]attestedMessage, error)
}

// burn is one CCTP burn by the account towards a manager, from the Ethereum DepositForBurn log.
type burn struct {
	TxHash   common.Hash
	LogIndex uint
	Block    uint64
	Amount   *big.Int

	// Set once Circle has attested it. Circle is not asked again afterwards.
	message, attestation []byte
	nonce                common.Hash
	delivered            bool
}

func (b *burn) attested() bool { return b.message != nil }

type burnKey struct {
	tx    common.Hash
	index uint
}

// transit tracks the burns towards one manager that have not been delivered. It holds no durable
// state: after a restart the burn logs are scanned again and every burn is re-resolved.
type transit struct {
	manager                         common.Address
	sourceDomain, destinationDomain uint32
	burns                           map[burnKey]*burn
	reserved                        map[common.Hash]bool // Keep observed delivery for journaled burns.
}

func newTransit(manager common.Address, sourceDomain, destinationDomain uint32) *transit {
	return &transit{manager: manager, sourceDomain: sourceDomain, destinationDomain: destinationDomain, burns: make(map[burnKey]*burn)}
}

// add records a burn from the log scan; a burn already known keeps its resolved state.
func (t *transit) add(b burn) {
	key := burnKey{b.TxHash, b.LogIndex}
	if _, known := t.burns[key]; !known {
		t.burns[key] = &b
	}
}

// sync makes the tracked burns in Ethereum blocks from onwards match found, the logs just read
// there: new ones are added, and one whose log is gone, because its block was reorganised out, is
// dropped. A burn left tracked without its log would count as in transit forever.
func (t *transit) sync(from uint64, found []burn) {
	present := make(map[burnKey]bool, len(found))
	for _, b := range found {
		present[burnKey{b.TxHash, b.LogIndex}] = true
		t.add(b)
	}
	for key, b := range t.burns {
		if b.Block >= from && !present[key] {
			delete(t.burns, key)
		}
	}
}

// reconcile resolves every tracked burn and returns the amount still in transit and the attested
// burns awaiting delivery. used reads the destination MessageTransmitter's usedNonces at the same
// pinned block the manager's balance is read at, so an amount is counted in exactly one of the two.
// Any read failure is returned: the amount in transit is then unknown for this pass.
func (t *transit) reconcile(ctx context.Context, api attestations, used func(context.Context, common.Hash) (bool, error)) (inTransit *big.Int, deliverable []*burn, err error) {
	inTransit = new(big.Int)
	claimed := make(map[common.Hash]bool) // nonces already matched to a burn
	for _, b := range t.burns {
		if b.attested() {
			claimed[b.nonce] = true
		}
	}
	for key, b := range t.burns {
		if !b.attested() {
			messages, err := api.Messages(ctx, t.sourceDomain, b.TxHash)
			if err != nil {
				return nil, nil, errors.Errorf("attestation of burn %s: %w", b.TxHash.Hex(), err)
			}
			if err := t.attest(b, messages, claimed); err != nil {
				return nil, nil, err
			}
		}
		if b.attested() {
			delivered, err := used(ctx, b.nonce)
			if err != nil {
				return nil, nil, errors.Errorf("usedNonces of burn %s: %w", b.TxHash.Hex(), err)
			}
			b.delivered = delivered
			if delivered {
				if !t.reserved[b.TxHash] {
					delete(t.burns, key)
				}
				continue
			}
			deliverable = append(deliverable, b)
		}
		inTransit.Add(inTransit, b.Amount)
	}
	return inTransit, deliverable, nil
}

// attest adopts the complete message that is this burn: same destination, recipient and amount, and
// not already matched to another burn of the same transaction.
func (t *transit) attest(b *burn, messages []attestedMessage, claimed map[common.Hash]bool) error {
	for _, candidate := range messages {
		if !candidate.Complete || len(candidate.Message) == 0 || len(candidate.Attestation) == 0 {
			continue
		}
		parsed, err := parseCCTPMessage(candidate.Message)
		if err != nil {
			return errors.Errorf("attested message of burn %s: %w", b.TxHash.Hex(), err)
		}
		if parsed.DestinationDomain != t.destinationDomain || parsed.MintRecipient != t.manager || parsed.Amount.Cmp(b.Amount) != 0 || claimed[parsed.Nonce] {
			continue
		}
		b.message, b.attestation, b.nonce = candidate.Message, candidate.Attestation, parsed.Nonce
		claimed[parsed.Nonce] = true
		return nil
	}
	return nil
}
