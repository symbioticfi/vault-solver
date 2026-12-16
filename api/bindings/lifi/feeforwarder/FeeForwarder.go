// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package feeforwarder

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

// FeeForwarderFeeDistribution is an auto generated low-level Go binding around an user-defined struct.
type FeeForwarderFeeDistribution struct {
	Recipient common.Address
	Amount    *big.Int
}

// FeeForwarderMetaData contains all meta data concerning the FeeForwarder contract.
var FeeForwarderMetaData = bind.MetaData{
	ABI: "[{\"inputs\":[{\"internalType\":\"address\",\"name\":\"_token\",\"type\":\"address\"},{\"components\":[{\"internalType\":\"address\",\"name\":\"recipient\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"amount\",\"type\":\"uint256\"}],\"internalType\":\"structFeeForwarder.FeeDistribution[]\",\"name\":\"_distributions\",\"type\":\"tuple[]\"}],\"name\":\"forwardERC20Fees\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"}]",
	ID:  "FeeForwarder",
}

// FeeForwarder is an auto generated Go binding around an Ethereum contract.
type FeeForwarder struct {
	abi abi.ABI
}

// NewFeeForwarder creates a new instance of FeeForwarder.
func NewFeeForwarder() *FeeForwarder {
	parsed, err := FeeForwarderMetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &FeeForwarder{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *FeeForwarder) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackForwardERC20Fees is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x332d746b.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function forwardERC20Fees(address _token, (address,uint256)[] _distributions) returns()
func (feeForwarder *FeeForwarder) PackForwardERC20Fees(token common.Address, distributions []FeeForwarderFeeDistribution) []byte {
	enc, err := feeForwarder.abi.Pack("forwardERC20Fees", token, distributions)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackForwardERC20Fees is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x332d746b.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function forwardERC20Fees(address _token, (address,uint256)[] _distributions) returns()
func (feeForwarder *FeeForwarder) TryPackForwardERC20Fees(token common.Address, distributions []FeeForwarderFeeDistribution) ([]byte, error) {
	return feeForwarder.abi.Pack("forwardERC20Fees", token, distributions)
}
