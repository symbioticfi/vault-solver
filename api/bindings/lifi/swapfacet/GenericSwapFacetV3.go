// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package swapfacet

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

// LibSwapSwapData is an auto generated low-level Go binding around an user-defined struct.
type LibSwapSwapData struct {
	CallTo           common.Address
	ApproveTo        common.Address
	SendingAssetId   common.Address
	ReceivingAssetId common.Address
	FromAmount       *big.Int
	CallData         []byte
	RequiresDeposit  bool
}

// GenericSwapFacetV3MetaData contains all meta data concerning the GenericSwapFacetV3 contract.
var GenericSwapFacetV3MetaData = bind.MetaData{
	ABI: "[{\"inputs\":[],\"name\":\"ContractCallNotAllowed\",\"type\":\"error\"},{\"inputs\":[{\"internalType\":\"uint256\",\"name\":\"minAmount\",\"type\":\"uint256\"},{\"internalType\":\"uint256\",\"name\":\"receivedAmount\",\"type\":\"uint256\"}],\"name\":\"CumulativeSlippageTooHigh\",\"type\":\"error\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"_transactionId\",\"type\":\"bytes32\"},{\"internalType\":\"string\",\"name\":\"_integrator\",\"type\":\"string\"},{\"internalType\":\"string\",\"name\":\"_referrer\",\"type\":\"string\"},{\"internalType\":\"addresspayable\",\"name\":\"_receiver\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"_minAmountOut\",\"type\":\"uint256\"},{\"components\":[{\"internalType\":\"address\",\"name\":\"callTo\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"approveTo\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"sendingAssetId\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"receivingAssetId\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"fromAmount\",\"type\":\"uint256\"},{\"internalType\":\"bytes\",\"name\":\"callData\",\"type\":\"bytes\"},{\"internalType\":\"bool\",\"name\":\"requiresDeposit\",\"type\":\"bool\"}],\"internalType\":\"structLibSwap.SwapData[]\",\"name\":\"_swapData\",\"type\":\"tuple[]\"}],\"name\":\"swapTokensMultipleV3ERC20ToERC20\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"},{\"inputs\":[{\"internalType\":\"bytes32\",\"name\":\"_transactionId\",\"type\":\"bytes32\"},{\"internalType\":\"string\",\"name\":\"_integrator\",\"type\":\"string\"},{\"internalType\":\"string\",\"name\":\"_referrer\",\"type\":\"string\"},{\"internalType\":\"addresspayable\",\"name\":\"_receiver\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"_minAmountOut\",\"type\":\"uint256\"},{\"components\":[{\"internalType\":\"address\",\"name\":\"callTo\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"approveTo\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"sendingAssetId\",\"type\":\"address\"},{\"internalType\":\"address\",\"name\":\"receivingAssetId\",\"type\":\"address\"},{\"internalType\":\"uint256\",\"name\":\"fromAmount\",\"type\":\"uint256\"},{\"internalType\":\"bytes\",\"name\":\"callData\",\"type\":\"bytes\"},{\"internalType\":\"bool\",\"name\":\"requiresDeposit\",\"type\":\"bool\"}],\"internalType\":\"structLibSwap.SwapData\",\"name\":\"_swapData\",\"type\":\"tuple\"}],\"name\":\"swapTokensSingleV3ERC20ToERC20\",\"outputs\":[],\"stateMutability\":\"nonpayable\",\"type\":\"function\"}]",
	ID:  "GenericSwapFacetV3",
}

// GenericSwapFacetV3 is an auto generated Go binding around an Ethereum contract.
type GenericSwapFacetV3 struct {
	abi abi.ABI
}

// NewGenericSwapFacetV3 creates a new instance of GenericSwapFacetV3.
func NewGenericSwapFacetV3() *GenericSwapFacetV3 {
	parsed, err := GenericSwapFacetV3MetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &GenericSwapFacetV3{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *GenericSwapFacetV3) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackSwapTokensMultipleV3ERC20ToERC20 is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x5fd9ae2e.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function swapTokensMultipleV3ERC20ToERC20(bytes32 _transactionId, string _integrator, string _referrer, address _receiver, uint256 _minAmountOut, (address,address,address,address,uint256,bytes,bool)[] _swapData) returns()
func (genericSwapFacetV3 *GenericSwapFacetV3) PackSwapTokensMultipleV3ERC20ToERC20(transactionId [32]byte, integrator string, referrer string, receiver common.Address, minAmountOut *big.Int, swapData []LibSwapSwapData) []byte {
	enc, err := genericSwapFacetV3.abi.Pack("swapTokensMultipleV3ERC20ToERC20", transactionId, integrator, referrer, receiver, minAmountOut, swapData)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackSwapTokensMultipleV3ERC20ToERC20 is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x5fd9ae2e.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function swapTokensMultipleV3ERC20ToERC20(bytes32 _transactionId, string _integrator, string _referrer, address _receiver, uint256 _minAmountOut, (address,address,address,address,uint256,bytes,bool)[] _swapData) returns()
func (genericSwapFacetV3 *GenericSwapFacetV3) TryPackSwapTokensMultipleV3ERC20ToERC20(transactionId [32]byte, integrator string, referrer string, receiver common.Address, minAmountOut *big.Int, swapData []LibSwapSwapData) ([]byte, error) {
	return genericSwapFacetV3.abi.Pack("swapTokensMultipleV3ERC20ToERC20", transactionId, integrator, referrer, receiver, minAmountOut, swapData)
}

// PackSwapTokensSingleV3ERC20ToERC20 is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x4666fc80.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function swapTokensSingleV3ERC20ToERC20(bytes32 _transactionId, string _integrator, string _referrer, address _receiver, uint256 _minAmountOut, (address,address,address,address,uint256,bytes,bool) _swapData) returns()
func (genericSwapFacetV3 *GenericSwapFacetV3) PackSwapTokensSingleV3ERC20ToERC20(transactionId [32]byte, integrator string, referrer string, receiver common.Address, minAmountOut *big.Int, swapData LibSwapSwapData) []byte {
	enc, err := genericSwapFacetV3.abi.Pack("swapTokensSingleV3ERC20ToERC20", transactionId, integrator, referrer, receiver, minAmountOut, swapData)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackSwapTokensSingleV3ERC20ToERC20 is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x4666fc80.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function swapTokensSingleV3ERC20ToERC20(bytes32 _transactionId, string _integrator, string _referrer, address _receiver, uint256 _minAmountOut, (address,address,address,address,uint256,bytes,bool) _swapData) returns()
func (genericSwapFacetV3 *GenericSwapFacetV3) TryPackSwapTokensSingleV3ERC20ToERC20(transactionId [32]byte, integrator string, referrer string, receiver common.Address, minAmountOut *big.Int, swapData LibSwapSwapData) ([]byte, error) {
	return genericSwapFacetV3.abi.Pack("swapTokensSingleV3ERC20ToERC20", transactionId, integrator, referrer, receiver, minAmountOut, swapData)
}

// UnpackError attempts to decode the provided error data using user-defined
// error definitions.
func (genericSwapFacetV3 *GenericSwapFacetV3) UnpackError(raw []byte) (any, error) {
	if bytes.Equal(raw[:4], genericSwapFacetV3.abi.Errors["ContractCallNotAllowed"].ID.Bytes()[:4]) {
		return genericSwapFacetV3.UnpackContractCallNotAllowedError(raw[4:])
	}
	if bytes.Equal(raw[:4], genericSwapFacetV3.abi.Errors["CumulativeSlippageTooHigh"].ID.Bytes()[:4]) {
		return genericSwapFacetV3.UnpackCumulativeSlippageTooHighError(raw[4:])
	}
	return nil, errors.New("Unknown error")
}

// GenericSwapFacetV3ContractCallNotAllowed represents a ContractCallNotAllowed error raised by the GenericSwapFacetV3 contract.
type GenericSwapFacetV3ContractCallNotAllowed struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error ContractCallNotAllowed()
func GenericSwapFacetV3ContractCallNotAllowedErrorID() common.Hash {
	return common.HexToHash("0x9453980471298a4c0bcd957e75c3204fea8fe9e9ffcf0b4956831c5d44359ab9")
}

// UnpackContractCallNotAllowedError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error ContractCallNotAllowed()
func (genericSwapFacetV3 *GenericSwapFacetV3) UnpackContractCallNotAllowedError(raw []byte) (*GenericSwapFacetV3ContractCallNotAllowed, error) {
	out := new(GenericSwapFacetV3ContractCallNotAllowed)
	if err := genericSwapFacetV3.abi.UnpackIntoInterface(out, "ContractCallNotAllowed", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// GenericSwapFacetV3CumulativeSlippageTooHigh represents a CumulativeSlippageTooHigh error raised by the GenericSwapFacetV3 contract.
type GenericSwapFacetV3CumulativeSlippageTooHigh struct {
	MinAmount      *big.Int
	ReceivedAmount *big.Int
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error CumulativeSlippageTooHigh(uint256 minAmount, uint256 receivedAmount)
func GenericSwapFacetV3CumulativeSlippageTooHighErrorID() common.Hash {
	return common.HexToHash("0x275c273cb91b378e86589bab024db62e0f032ec6712cdc1e1078f23822efb5e7")
}

// UnpackCumulativeSlippageTooHighError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error CumulativeSlippageTooHigh(uint256 minAmount, uint256 receivedAmount)
func (genericSwapFacetV3 *GenericSwapFacetV3) UnpackCumulativeSlippageTooHighError(raw []byte) (*GenericSwapFacetV3CumulativeSlippageTooHigh, error) {
	out := new(GenericSwapFacetV3CumulativeSlippageTooHigh)
	if err := genericSwapFacetV3.abi.UnpackIntoInterface(out, "CumulativeSlippageTooHigh", raw); err != nil {
		return nil, err
	}
	return out, nil
}
