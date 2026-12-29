// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package allowanceholder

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

// AllowanceHolderMetaData contains all meta data concerning the AllowanceHolder contract.
var AllowanceHolderMetaData = bind.MetaData{
	ABI: "[{\"type\":\"function\",\"name\":\"exec\",\"inputs\":[{\"name\":\"operator\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"token\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"amount\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"target\",\"type\":\"address\",\"internalType\":\"addresspayable\"},{\"name\":\"data\",\"type\":\"bytes\",\"internalType\":\"bytes\"}],\"outputs\":[{\"name\":\"result\",\"type\":\"bytes\",\"internalType\":\"bytes\"}],\"stateMutability\":\"payable\"},{\"type\":\"function\",\"name\":\"transferFrom\",\"inputs\":[{\"name\":\"token\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"owner\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"recipient\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"amount\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"outputs\":[{\"name\":\"\",\"type\":\"bool\",\"internalType\":\"bool\"}],\"stateMutability\":\"nonpayable\"}]",
	ID:  "AllowanceHolder",
}

// AllowanceHolder is an auto generated Go binding around an Ethereum contract.
type AllowanceHolder struct {
	abi abi.ABI
}

// GetABI returns the ABI associated with this contract binding.
func (c *AllowanceHolder) GetABI() abi.ABI {
	return c.abi
}

// NewAllowanceHolder creates a new instance of AllowanceHolder.
func NewAllowanceHolder() *AllowanceHolder {
	parsed, err := AllowanceHolderMetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &AllowanceHolder{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *AllowanceHolder) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackExec is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x2213bc0b.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function exec(address operator, address token, uint256 amount, address target, bytes data) payable returns(bytes result)
func (allowanceHolder *AllowanceHolder) PackExec(operator common.Address, token common.Address, amount *big.Int, target common.Address, data []byte) []byte {
	enc, err := allowanceHolder.abi.Pack("exec", operator, token, amount, target, data)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackExec is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x2213bc0b.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function exec(address operator, address token, uint256 amount, address target, bytes data) payable returns(bytes result)
func (allowanceHolder *AllowanceHolder) TryPackExec(operator common.Address, token common.Address, amount *big.Int, target common.Address, data []byte) ([]byte, error) {
	return allowanceHolder.abi.Pack("exec", operator, token, amount, target, data)
}

// UnpackExec is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x2213bc0b.
//
// Solidity: function exec(address operator, address token, uint256 amount, address target, bytes data) payable returns(bytes result)
func (allowanceHolder *AllowanceHolder) UnpackExec(data []byte) ([]byte, error) {
	out, err := allowanceHolder.abi.Unpack("exec", data)
	if err != nil {
		return *new([]byte), err
	}
	out0 := *abi.ConvertType(out[0], new([]byte)).(*[]byte)
	return out0, nil
}

// PackTransferFrom is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x15dacbea.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function transferFrom(address token, address owner, address recipient, uint256 amount) returns(bool)
func (allowanceHolder *AllowanceHolder) PackTransferFrom(token common.Address, owner common.Address, recipient common.Address, amount *big.Int) []byte {
	enc, err := allowanceHolder.abi.Pack("transferFrom", token, owner, recipient, amount)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackTransferFrom is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x15dacbea.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function transferFrom(address token, address owner, address recipient, uint256 amount) returns(bool)
func (allowanceHolder *AllowanceHolder) TryPackTransferFrom(token common.Address, owner common.Address, recipient common.Address, amount *big.Int) ([]byte, error) {
	return allowanceHolder.abi.Pack("transferFrom", token, owner, recipient, amount)
}

// UnpackTransferFrom is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x15dacbea.
//
// Solidity: function transferFrom(address token, address owner, address recipient, uint256 amount) returns(bool)
func (allowanceHolder *AllowanceHolder) UnpackTransferFrom(data []byte) (bool, error) {
	out, err := allowanceHolder.abi.Unpack("transferFrom", data)
	if err != nil {
		return *new(bool), err
	}
	out0 := *abi.ConvertType(out[0], new(bool)).(*bool)
	return out0, nil
}
