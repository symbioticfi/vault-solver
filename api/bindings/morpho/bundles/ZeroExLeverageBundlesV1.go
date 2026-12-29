// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package bundles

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

// MarketParams is an auto generated low-level Go binding around an user-defined struct.
type MarketParams struct {
	LoanToken       common.Address
	CollateralToken common.Address
	Oracle          common.Address
	Irm             common.Address
	Lltv            *big.Int
}

// ZeroExLeverageBundlesV1MetaData contains all meta data concerning the ZeroExLeverageBundlesV1 contract.
var ZeroExLeverageBundlesV1MetaData = bind.MetaData{
	ABI: "[{\"type\":\"function\",\"name\":\"zeroExLeverageBundlesV1Close\",\"inputs\":[{\"name\":\"marketParams\",\"type\":\"tuple\",\"internalType\":\"structMarketParams\",\"components\":[{\"name\":\"loanToken\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"collateralToken\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"oracle\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"irm\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"lltv\",\"type\":\"uint256\",\"internalType\":\"uint256\"}]},{\"name\":\"maxSpent\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"minReceived\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"swapData\",\"type\":\"bytes\",\"internalType\":\"bytes\"},{\"name\":\"deadline\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"type\":\"function\",\"name\":\"zeroExLeverageBundlesV1Delever\",\"inputs\":[{\"name\":\"marketParams\",\"type\":\"tuple\",\"internalType\":\"structMarketParams\",\"components\":[{\"name\":\"loanToken\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"collateralToken\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"oracle\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"irm\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"lltv\",\"type\":\"uint256\",\"internalType\":\"uint256\"}]},{\"name\":\"maxSpent\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"minReceived\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"swapData\",\"type\":\"bytes\",\"internalType\":\"bytes\"},{\"name\":\"maxLtv\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"deadline\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"type\":\"error\",\"name\":\"DeadlinePassed\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"ExcessiveInput\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"InsufficientOutput\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"LtvExceeded\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"Reentrancy\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"UnauthorizedCallback\",\"inputs\":[]}]",
	ID:  "ZeroExLeverageBundlesV1",
}

// ZeroExLeverageBundlesV1 is an auto generated Go binding around an Ethereum contract.
type ZeroExLeverageBundlesV1 struct {
	abi abi.ABI
}

// GetABI returns the ABI associated with this contract binding.
func (c *ZeroExLeverageBundlesV1) GetABI() abi.ABI {
	return c.abi
}

// NewZeroExLeverageBundlesV1 creates a new instance of ZeroExLeverageBundlesV1.
func NewZeroExLeverageBundlesV1() *ZeroExLeverageBundlesV1 {
	parsed, err := ZeroExLeverageBundlesV1MetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &ZeroExLeverageBundlesV1{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *ZeroExLeverageBundlesV1) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackZeroExLeverageBundlesV1Close is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xfe0b5c21.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function zeroExLeverageBundlesV1Close((address,address,address,address,uint256) marketParams, uint256 maxSpent, uint256 minReceived, bytes swapData, uint256 deadline) returns()
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) PackZeroExLeverageBundlesV1Close(marketParams MarketParams, maxSpent *big.Int, minReceived *big.Int, swapData []byte, deadline *big.Int) []byte {
	enc, err := zeroExLeverageBundlesV1.abi.Pack("zeroExLeverageBundlesV1Close", marketParams, maxSpent, minReceived, swapData, deadline)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackZeroExLeverageBundlesV1Close is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xfe0b5c21.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function zeroExLeverageBundlesV1Close((address,address,address,address,uint256) marketParams, uint256 maxSpent, uint256 minReceived, bytes swapData, uint256 deadline) returns()
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) TryPackZeroExLeverageBundlesV1Close(marketParams MarketParams, maxSpent *big.Int, minReceived *big.Int, swapData []byte, deadline *big.Int) ([]byte, error) {
	return zeroExLeverageBundlesV1.abi.Pack("zeroExLeverageBundlesV1Close", marketParams, maxSpent, minReceived, swapData, deadline)
}

// PackZeroExLeverageBundlesV1Delever is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xfbefa75e.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function zeroExLeverageBundlesV1Delever((address,address,address,address,uint256) marketParams, uint256 maxSpent, uint256 minReceived, bytes swapData, uint256 maxLtv, uint256 deadline) returns()
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) PackZeroExLeverageBundlesV1Delever(marketParams MarketParams, maxSpent *big.Int, minReceived *big.Int, swapData []byte, maxLtv *big.Int, deadline *big.Int) []byte {
	enc, err := zeroExLeverageBundlesV1.abi.Pack("zeroExLeverageBundlesV1Delever", marketParams, maxSpent, minReceived, swapData, maxLtv, deadline)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackZeroExLeverageBundlesV1Delever is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xfbefa75e.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function zeroExLeverageBundlesV1Delever((address,address,address,address,uint256) marketParams, uint256 maxSpent, uint256 minReceived, bytes swapData, uint256 maxLtv, uint256 deadline) returns()
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) TryPackZeroExLeverageBundlesV1Delever(marketParams MarketParams, maxSpent *big.Int, minReceived *big.Int, swapData []byte, maxLtv *big.Int, deadline *big.Int) ([]byte, error) {
	return zeroExLeverageBundlesV1.abi.Pack("zeroExLeverageBundlesV1Delever", marketParams, maxSpent, minReceived, swapData, maxLtv, deadline)
}

// UnpackError attempts to decode the provided error data using user-defined
// error definitions.
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) UnpackError(raw []byte) (any, error) {
	if bytes.Equal(raw[:4], zeroExLeverageBundlesV1.abi.Errors["DeadlinePassed"].ID.Bytes()[:4]) {
		return zeroExLeverageBundlesV1.UnpackDeadlinePassedError(raw[4:])
	}
	if bytes.Equal(raw[:4], zeroExLeverageBundlesV1.abi.Errors["ExcessiveInput"].ID.Bytes()[:4]) {
		return zeroExLeverageBundlesV1.UnpackExcessiveInputError(raw[4:])
	}
	if bytes.Equal(raw[:4], zeroExLeverageBundlesV1.abi.Errors["InsufficientOutput"].ID.Bytes()[:4]) {
		return zeroExLeverageBundlesV1.UnpackInsufficientOutputError(raw[4:])
	}
	if bytes.Equal(raw[:4], zeroExLeverageBundlesV1.abi.Errors["LtvExceeded"].ID.Bytes()[:4]) {
		return zeroExLeverageBundlesV1.UnpackLtvExceededError(raw[4:])
	}
	if bytes.Equal(raw[:4], zeroExLeverageBundlesV1.abi.Errors["Reentrancy"].ID.Bytes()[:4]) {
		return zeroExLeverageBundlesV1.UnpackReentrancyError(raw[4:])
	}
	if bytes.Equal(raw[:4], zeroExLeverageBundlesV1.abi.Errors["UnauthorizedCallback"].ID.Bytes()[:4]) {
		return zeroExLeverageBundlesV1.UnpackUnauthorizedCallbackError(raw[4:])
	}
	return nil, errors.New("Unknown error")
}

// ZeroExLeverageBundlesV1DeadlinePassed represents a DeadlinePassed error raised by the ZeroExLeverageBundlesV1 contract.
type ZeroExLeverageBundlesV1DeadlinePassed struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error DeadlinePassed()
func ZeroExLeverageBundlesV1DeadlinePassedErrorID() common.Hash {
	return common.HexToHash("0x70f65caac7c09036bde4bbed5e995a002d66fa61e6f109973be165cfef0a86ce")
}

// UnpackDeadlinePassedError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error DeadlinePassed()
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) UnpackDeadlinePassedError(raw []byte) (*ZeroExLeverageBundlesV1DeadlinePassed, error) {
	out := new(ZeroExLeverageBundlesV1DeadlinePassed)
	if err := zeroExLeverageBundlesV1.abi.UnpackIntoInterface(out, "DeadlinePassed", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// ZeroExLeverageBundlesV1ExcessiveInput represents a ExcessiveInput error raised by the ZeroExLeverageBundlesV1 contract.
type ZeroExLeverageBundlesV1ExcessiveInput struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error ExcessiveInput()
func ZeroExLeverageBundlesV1ExcessiveInputErrorID() common.Hash {
	return common.HexToHash("0xbd750b8269df48145b1f95b4abf31804bfce70a051b435ae4a8b6d997091f4e1")
}

// UnpackExcessiveInputError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error ExcessiveInput()
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) UnpackExcessiveInputError(raw []byte) (*ZeroExLeverageBundlesV1ExcessiveInput, error) {
	out := new(ZeroExLeverageBundlesV1ExcessiveInput)
	if err := zeroExLeverageBundlesV1.abi.UnpackIntoInterface(out, "ExcessiveInput", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// ZeroExLeverageBundlesV1InsufficientOutput represents a InsufficientOutput error raised by the ZeroExLeverageBundlesV1 contract.
type ZeroExLeverageBundlesV1InsufficientOutput struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error InsufficientOutput()
func ZeroExLeverageBundlesV1InsufficientOutputErrorID() common.Hash {
	return common.HexToHash("0xbb2875c3574c14b194fbf373bd0bc7b5267770c1855b6f7cd504981104fcd67a")
}

// UnpackInsufficientOutputError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error InsufficientOutput()
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) UnpackInsufficientOutputError(raw []byte) (*ZeroExLeverageBundlesV1InsufficientOutput, error) {
	out := new(ZeroExLeverageBundlesV1InsufficientOutput)
	if err := zeroExLeverageBundlesV1.abi.UnpackIntoInterface(out, "InsufficientOutput", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// ZeroExLeverageBundlesV1LtvExceeded represents a LtvExceeded error raised by the ZeroExLeverageBundlesV1 contract.
type ZeroExLeverageBundlesV1LtvExceeded struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error LtvExceeded()
func ZeroExLeverageBundlesV1LtvExceededErrorID() common.Hash {
	return common.HexToHash("0x8c0fe5c3401ae5fc8094bbb610ea42bbdd6047194e2609cc50eb7b535bc432ca")
}

// UnpackLtvExceededError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error LtvExceeded()
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) UnpackLtvExceededError(raw []byte) (*ZeroExLeverageBundlesV1LtvExceeded, error) {
	out := new(ZeroExLeverageBundlesV1LtvExceeded)
	if err := zeroExLeverageBundlesV1.abi.UnpackIntoInterface(out, "LtvExceeded", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// ZeroExLeverageBundlesV1Reentrancy represents a Reentrancy error raised by the ZeroExLeverageBundlesV1 contract.
type ZeroExLeverageBundlesV1Reentrancy struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error Reentrancy()
func ZeroExLeverageBundlesV1ReentrancyErrorID() common.Hash {
	return common.HexToHash("0xab143c06c9772d69bbbc9f2fe74acd02f810e93b099f3d1dac8448ac9ae35991")
}

// UnpackReentrancyError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error Reentrancy()
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) UnpackReentrancyError(raw []byte) (*ZeroExLeverageBundlesV1Reentrancy, error) {
	out := new(ZeroExLeverageBundlesV1Reentrancy)
	if err := zeroExLeverageBundlesV1.abi.UnpackIntoInterface(out, "Reentrancy", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// ZeroExLeverageBundlesV1UnauthorizedCallback represents a UnauthorizedCallback error raised by the ZeroExLeverageBundlesV1 contract.
type ZeroExLeverageBundlesV1UnauthorizedCallback struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error UnauthorizedCallback()
func ZeroExLeverageBundlesV1UnauthorizedCallbackErrorID() common.Hash {
	return common.HexToHash("0xf5c6c81aaa7d9bc6d99e1f4029193a8bf5478f983406aee698f2740ad353b469")
}

// UnpackUnauthorizedCallbackError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error UnauthorizedCallback()
func (zeroExLeverageBundlesV1 *ZeroExLeverageBundlesV1) UnpackUnauthorizedCallbackError(raw []byte) (*ZeroExLeverageBundlesV1UnauthorizedCallback, error) {
	out := new(ZeroExLeverageBundlesV1UnauthorizedCallback)
	if err := zeroExLeverageBundlesV1.abi.UnpackIntoInterface(out, "UnauthorizedCallback", raw); err != nil {
		return nil, err
	}
	return out, nil
}
