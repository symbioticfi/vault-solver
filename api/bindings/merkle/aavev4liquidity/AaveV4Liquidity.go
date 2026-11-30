// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package aavev4liquidity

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

// AaveV4LiquidityMetaData contains all meta data concerning the AaveV4Liquidity contract.
var AaveV4LiquidityMetaData = bind.MetaData{
	ABI: "[{\"type\":\"function\",\"name\":\"liquidity\",\"inputs\":[{\"name\":\"spoke\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"reserveId\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"account\",\"type\":\"address\",\"internalType\":\"address\"}],\"outputs\":[{\"name\":\"\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"stateMutability\":\"view\"},{\"type\":\"function\",\"name\":\"getReserve\",\"inputs\":[{\"name\":\"reserveId\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"outputs\":[{\"name\":\"\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"\",\"type\":\"uint16\",\"internalType\":\"uint16\"},{\"name\":\"\",\"type\":\"uint8\",\"internalType\":\"uint8\"},{\"name\":\"\",\"type\":\"uint24\",\"internalType\":\"uint24\"},{\"name\":\"\",\"type\":\"uint8\",\"internalType\":\"uint8\"},{\"name\":\"\",\"type\":\"uint32\",\"internalType\":\"uint32\"}],\"stateMutability\":\"view\"},{\"type\":\"function\",\"name\":\"getAssetLiquidity\",\"inputs\":[{\"name\":\"assetId\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"outputs\":[{\"name\":\"\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"stateMutability\":\"view\"}]",
	ID:  "AaveV4Liquidity",
}

// AaveV4Liquidity is an auto generated Go binding around an Ethereum contract.
type AaveV4Liquidity struct {
	abi abi.ABI
}

// GetABI returns the ABI associated with this contract binding.
func (c *AaveV4Liquidity) GetABI() abi.ABI {
	return c.abi
}

// NewAaveV4Liquidity creates a new instance of AaveV4Liquidity.
func NewAaveV4Liquidity() *AaveV4Liquidity {
	parsed, err := AaveV4LiquidityMetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &AaveV4Liquidity{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *AaveV4Liquidity) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackGetAssetLiquidity is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x9f9b1990.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function getAssetLiquidity(uint256 assetId) view returns(uint256)
func (aaveV4Liquidity *AaveV4Liquidity) PackGetAssetLiquidity(assetId *big.Int) []byte {
	enc, err := aaveV4Liquidity.abi.Pack("getAssetLiquidity", assetId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackGetAssetLiquidity is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x9f9b1990.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function getAssetLiquidity(uint256 assetId) view returns(uint256)
func (aaveV4Liquidity *AaveV4Liquidity) TryPackGetAssetLiquidity(assetId *big.Int) ([]byte, error) {
	return aaveV4Liquidity.abi.Pack("getAssetLiquidity", assetId)
}

// UnpackGetAssetLiquidity is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x9f9b1990.
//
// Solidity: function getAssetLiquidity(uint256 assetId) view returns(uint256)
func (aaveV4Liquidity *AaveV4Liquidity) UnpackGetAssetLiquidity(data []byte) (*big.Int, error) {
	out, err := aaveV4Liquidity.abi.Unpack("getAssetLiquidity", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// PackGetReserve is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x77778db3.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function getReserve(uint256 reserveId) view returns(address, address, uint16, uint8, uint24, uint8, uint32)
func (aaveV4Liquidity *AaveV4Liquidity) PackGetReserve(reserveId *big.Int) []byte {
	enc, err := aaveV4Liquidity.abi.Pack("getReserve", reserveId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackGetReserve is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x77778db3.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function getReserve(uint256 reserveId) view returns(address, address, uint16, uint8, uint24, uint8, uint32)
func (aaveV4Liquidity *AaveV4Liquidity) TryPackGetReserve(reserveId *big.Int) ([]byte, error) {
	return aaveV4Liquidity.abi.Pack("getReserve", reserveId)
}

// GetReserveOutput serves as a container for the return parameters of contract
// method GetReserve.
type GetReserveOutput struct {
	Arg0 common.Address
	Arg1 common.Address
	Arg2 uint16
	Arg3 uint8
	Arg4 *big.Int
	Arg5 uint8
	Arg6 uint32
}

// UnpackGetReserve is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x77778db3.
//
// Solidity: function getReserve(uint256 reserveId) view returns(address, address, uint16, uint8, uint24, uint8, uint32)
func (aaveV4Liquidity *AaveV4Liquidity) UnpackGetReserve(data []byte) (GetReserveOutput, error) {
	out, err := aaveV4Liquidity.abi.Unpack("getReserve", data)
	outstruct := new(GetReserveOutput)
	if err != nil {
		return *outstruct, err
	}
	outstruct.Arg0 = *abi.ConvertType(out[0], new(common.Address)).(*common.Address)
	outstruct.Arg1 = *abi.ConvertType(out[1], new(common.Address)).(*common.Address)
	outstruct.Arg2 = *abi.ConvertType(out[2], new(uint16)).(*uint16)
	outstruct.Arg3 = *abi.ConvertType(out[3], new(uint8)).(*uint8)
	outstruct.Arg4 = abi.ConvertType(out[4], new(big.Int)).(*big.Int)
	outstruct.Arg5 = *abi.ConvertType(out[5], new(uint8)).(*uint8)
	outstruct.Arg6 = *abi.ConvertType(out[6], new(uint32)).(*uint32)
	return *outstruct, nil
}

// PackLiquidity is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x22196d40.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function liquidity(address spoke, uint256 reserveId, address account) view returns(uint256)
func (aaveV4Liquidity *AaveV4Liquidity) PackLiquidity(spoke common.Address, reserveId *big.Int, account common.Address) []byte {
	enc, err := aaveV4Liquidity.abi.Pack("liquidity", spoke, reserveId, account)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackLiquidity is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x22196d40.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function liquidity(address spoke, uint256 reserveId, address account) view returns(uint256)
func (aaveV4Liquidity *AaveV4Liquidity) TryPackLiquidity(spoke common.Address, reserveId *big.Int, account common.Address) ([]byte, error) {
	return aaveV4Liquidity.abi.Pack("liquidity", spoke, reserveId, account)
}

// UnpackLiquidity is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x22196d40.
//
// Solidity: function liquidity(address spoke, uint256 reserveId, address account) view returns(uint256)
func (aaveV4Liquidity *AaveV4Liquidity) UnpackLiquidity(data []byte) (*big.Int, error) {
	out, err := aaveV4Liquidity.abi.Unpack("liquidity", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}
