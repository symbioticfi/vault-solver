package threef

import (
	"encoding/binary"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rlp"
	"github.com/go-errors/errors"
)

// aliasOffset is the OP Stack offset applied to an Ethereum contract that calls into the L2.
var aliasOffset = new(big.Int).SetBytes(common.FromHex("0x1111000000000000000000000000000000001111"))

// l2Alias is the address an Ethereum contract acts as on an OP Stack chain. EOAs are not aliased.
func l2Alias(contract common.Address) common.Address {
	// BigToAddress keeps the low 160 bits, which is the modulo the alias wraps on.
	return common.BigToAddress(new(big.Int).Add(new(big.Int).SetBytes(contract.Bytes()), aliasOffset))
}

// portalDeposit is one OptimismPortal TransactionDeposited log, version 0.
type portalDeposit struct {
	// From is the L2 sender: already aliased by the portal when the depositor is a contract.
	From, To common.Address
	// Data is the L2 calldata.
	Data []byte
	// L2Hash is the hash the deposit has, or will have, on the L2.
	L2Hash common.Hash
}

// decodeDeposit derives the L2 transaction a portal deposit log produces, per the OP Stack deposit
// specification: the source hash commits to the L1 block hash and log index, and the L2 hash is the
// type 0x7E transaction over it. opaqueData is the log's packed
// (uint256 mint, uint256 value, uint64 gasLimit, bool isCreation, bytes data).
func decodeDeposit(l1BlockHash common.Hash, logIndex uint, from, to common.Address, opaqueData []byte) (portalDeposit, error) {
	const header = 32 + 32 + 8 + 1
	if len(opaqueData) < header {
		return portalDeposit{}, errors.Errorf("portal deposit opaque data is %d bytes, below the %d-byte header", len(opaqueData), header)
	}
	var index [32]byte
	binary.BigEndian.PutUint64(index[24:], uint64(logIndex))
	// Domain 0 is a user deposit.
	source := crypto.Keccak256Hash(make([]byte, 32), crypto.Keccak256(l1BlockHash[:], index[:]))
	recipient := to.Bytes()
	if opaqueData[72] != 0 {
		recipient = nil // contract creation
	}
	data := opaqueData[header:]
	payload, err := rlp.EncodeToBytes([]any{
		source, from, recipient,
		new(big.Int).SetBytes(opaqueData[:32]), new(big.Int).SetBytes(opaqueData[32:64]),
		binary.BigEndian.Uint64(opaqueData[64:72]),
		false, // isSystemTransaction
		data,
	})
	if err != nil {
		return portalDeposit{}, errors.Errorf("encode portal deposit: %w", err)
	}
	return portalDeposit{From: from, To: to, Data: data, L2Hash: crypto.Keccak256Hash([]byte{0x7e}, payload)}, nil
}
