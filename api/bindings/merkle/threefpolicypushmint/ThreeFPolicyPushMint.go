// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package threefpolicypushmint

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

// ThreeFPolicyPushMintMetaData contains all meta data concerning the ThreeFPolicyPushMint contract.
var ThreeFPolicyPushMintMetaData = bind.MetaData{
	ABI: "[{\"type\":\"function\",\"name\":\"beginPushMint\",\"inputs\":[{\"name\":\"fundingAsset\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"request\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"maxPrincipal\",\"type\":\"uint128\",\"internalType\":\"uint128\"},{\"name\":\"minYield\",\"type\":\"uint128\",\"internalType\":\"uint128\"}],\"outputs\":[],\"stateMutability\":\"nonpayable\"}]",
	ID:  "ThreeFPolicyPushMint",
}

// ThreeFPolicyPushMint is an auto generated Go binding around an Ethereum contract.
type ThreeFPolicyPushMint struct {
	abi abi.ABI
}

// GetABI returns the ABI associated with this contract binding.
func (c *ThreeFPolicyPushMint) GetABI() abi.ABI {
	return c.abi
}

// NewThreeFPolicyPushMint creates a new instance of ThreeFPolicyPushMint.
func NewThreeFPolicyPushMint() *ThreeFPolicyPushMint {
	parsed, err := ThreeFPolicyPushMintMetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &ThreeFPolicyPushMint{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *ThreeFPolicyPushMint) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackBeginPushMint is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x684bc278.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function beginPushMint(address fundingAsset, address request, uint128 maxPrincipal, uint128 minYield) returns()
func (threeFPolicyPushMint *ThreeFPolicyPushMint) PackBeginPushMint(fundingAsset common.Address, request common.Address, maxPrincipal *big.Int, minYield *big.Int) []byte {
	enc, err := threeFPolicyPushMint.abi.Pack("beginPushMint", fundingAsset, request, maxPrincipal, minYield)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackBeginPushMint is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x684bc278.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function beginPushMint(address fundingAsset, address request, uint128 maxPrincipal, uint128 minYield) returns()
func (threeFPolicyPushMint *ThreeFPolicyPushMint) TryPackBeginPushMint(fundingAsset common.Address, request common.Address, maxPrincipal *big.Int, minYield *big.Int) ([]byte, error) {
	return threeFPolicyPushMint.abi.Pack("beginPushMint", fundingAsset, request, maxPrincipal, minYield)
}
