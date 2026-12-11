// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package messagetransmitter

import (
	"bytes"
	"errors"
	"math/big"

	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/accounts/abi/bind/v2"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
)

// Reference imports to suppress errors if they are not otherwise used.
var (
	_ = bytes.Equal
	_ = errors.New
	_ = big.NewInt
	_ = common.Big1
	_ = types.BloomLookup
	_ = abi.ConvertType
)

// MessageTransmitterV2MetaData contains all meta data concerning the MessageTransmitterV2 contract.
var MessageTransmitterV2MetaData = bind.MetaData{
	ABI: "[{\"name\":\"localDomain\",\"type\":\"function\",\"inputs\":[],\"outputs\":[{\"name\":\"\",\"type\":\"uint32\",\"internalType\":\"uint32\"}],\"stateMutability\":\"view\"},{\"name\":\"receiveMessage\",\"type\":\"function\",\"inputs\":[{\"name\":\"message\",\"type\":\"bytes\",\"internalType\":\"bytes\"},{\"name\":\"attestation\",\"type\":\"bytes\",\"internalType\":\"bytes\"}],\"outputs\":[{\"name\":\"success\",\"type\":\"bool\",\"internalType\":\"bool\"}],\"stateMutability\":\"nonpayable\"},{\"name\":\"usedNonces\",\"type\":\"function\",\"inputs\":[{\"name\":\"\",\"type\":\"bytes32\",\"internalType\":\"bytes32\"}],\"outputs\":[{\"name\":\"\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"stateMutability\":\"view\"}]",
	ID:  "MessageTransmitterV2",
}

// MessageTransmitterV2 is an auto generated Go binding around an Ethereum contract.
type MessageTransmitterV2 struct {
	abi abi.ABI
}

// GetABI returns the ABI associated with this contract binding.
func (c *MessageTransmitterV2) GetABI() abi.ABI {
	return c.abi
}

// NewMessageTransmitterV2 creates a new instance of MessageTransmitterV2.
func NewMessageTransmitterV2() *MessageTransmitterV2 {
	parsed, err := MessageTransmitterV2MetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &MessageTransmitterV2{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *MessageTransmitterV2) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackLocalDomain is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x8d3638f4.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function localDomain() view returns(uint32)
func (messageTransmitterV2 *MessageTransmitterV2) PackLocalDomain() []byte {
	enc, err := messageTransmitterV2.abi.Pack("localDomain")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackLocalDomain is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x8d3638f4.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function localDomain() view returns(uint32)
func (messageTransmitterV2 *MessageTransmitterV2) TryPackLocalDomain() ([]byte, error) {
	return messageTransmitterV2.abi.Pack("localDomain")
}

// UnpackLocalDomain is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x8d3638f4.
//
// Solidity: function localDomain() view returns(uint32)
func (messageTransmitterV2 *MessageTransmitterV2) UnpackLocalDomain(data []byte) (uint32, error) {
	out, err := messageTransmitterV2.abi.Unpack("localDomain", data)
	if err != nil {
		return *new(uint32), err
	}
	out0 := *abi.ConvertType(out[0], new(uint32)).(*uint32)
	return out0, nil
}

// PackReceiveMessage is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x57ecfd28.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function receiveMessage(bytes message, bytes attestation) returns(bool success)
func (messageTransmitterV2 *MessageTransmitterV2) PackReceiveMessage(message []byte, attestation []byte) []byte {
	enc, err := messageTransmitterV2.abi.Pack("receiveMessage", message, attestation)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackReceiveMessage is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x57ecfd28.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function receiveMessage(bytes message, bytes attestation) returns(bool success)
func (messageTransmitterV2 *MessageTransmitterV2) TryPackReceiveMessage(message []byte, attestation []byte) ([]byte, error) {
	return messageTransmitterV2.abi.Pack("receiveMessage", message, attestation)
}

// UnpackReceiveMessage is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x57ecfd28.
//
// Solidity: function receiveMessage(bytes message, bytes attestation) returns(bool success)
func (messageTransmitterV2 *MessageTransmitterV2) UnpackReceiveMessage(data []byte) (bool, error) {
	out, err := messageTransmitterV2.abi.Unpack("receiveMessage", data)
	if err != nil {
		return *new(bool), err
	}
	out0 := *abi.ConvertType(out[0], new(bool)).(*bool)
	return out0, nil
}

// PackUsedNonces is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xfeb61724.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function usedNonces(bytes32 ) view returns(uint256)
func (messageTransmitterV2 *MessageTransmitterV2) PackUsedNonces(arg0 [32]byte) []byte {
	enc, err := messageTransmitterV2.abi.Pack("usedNonces", arg0)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackUsedNonces is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xfeb61724.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function usedNonces(bytes32 ) view returns(uint256)
func (messageTransmitterV2 *MessageTransmitterV2) TryPackUsedNonces(arg0 [32]byte) ([]byte, error) {
	return messageTransmitterV2.abi.Pack("usedNonces", arg0)
}

// UnpackUsedNonces is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xfeb61724.
//
// Solidity: function usedNonces(bytes32 ) view returns(uint256)
func (messageTransmitterV2 *MessageTransmitterV2) UnpackUsedNonces(data []byte) (*big.Int, error) {
	out, err := messageTransmitterV2.abi.Unpack("usedNonces", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}
