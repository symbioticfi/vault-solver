// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package tokenmessenger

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

// TokenMessengerV2MetaData contains all meta data concerning the TokenMessengerV2 contract.
var TokenMessengerV2MetaData = bind.MetaData{
	ABI: "[{\"name\":\"DepositForBurn\",\"type\":\"event\",\"inputs\":[{\"name\":\"burnToken\",\"type\":\"address\",\"indexed\":true,\"internalType\":\"address\"},{\"name\":\"amount\",\"type\":\"uint256\",\"indexed\":false,\"internalType\":\"uint256\"},{\"name\":\"depositor\",\"type\":\"address\",\"indexed\":true,\"internalType\":\"address\"},{\"name\":\"mintRecipient\",\"type\":\"bytes32\",\"indexed\":false,\"internalType\":\"bytes32\"},{\"name\":\"destinationDomain\",\"type\":\"uint32\",\"indexed\":false,\"internalType\":\"uint32\"},{\"name\":\"destinationTokenMessenger\",\"type\":\"bytes32\",\"indexed\":false,\"internalType\":\"bytes32\"},{\"name\":\"destinationCaller\",\"type\":\"bytes32\",\"indexed\":false,\"internalType\":\"bytes32\"},{\"name\":\"maxFee\",\"type\":\"uint256\",\"indexed\":false,\"internalType\":\"uint256\"},{\"name\":\"minFinalityThreshold\",\"type\":\"uint32\",\"indexed\":true,\"internalType\":\"uint32\"},{\"name\":\"hookData\",\"type\":\"bytes\",\"indexed\":false,\"internalType\":\"bytes\"}],\"anonymous\":false},{\"name\":\"depositForBurn\",\"type\":\"function\",\"inputs\":[{\"name\":\"amount\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"destinationDomain\",\"type\":\"uint32\",\"internalType\":\"uint32\"},{\"name\":\"mintRecipient\",\"type\":\"bytes32\",\"internalType\":\"bytes32\"},{\"name\":\"burnToken\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"destinationCaller\",\"type\":\"bytes32\",\"internalType\":\"bytes32\"},{\"name\":\"maxFee\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"minFinalityThreshold\",\"type\":\"uint32\",\"internalType\":\"uint32\"}],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"name\":\"localMessageTransmitter\",\"type\":\"function\",\"inputs\":[],\"outputs\":[{\"name\":\"\",\"type\":\"address\",\"internalType\":\"address\"}],\"stateMutability\":\"view\"},{\"type\":\"function\",\"name\":\"remoteTokenMessengers\",\"inputs\":[{\"name\":\"\",\"type\":\"uint32\",\"internalType\":\"uint32\"}],\"outputs\":[{\"name\":\"\",\"type\":\"bytes32\",\"internalType\":\"bytes32\"}],\"stateMutability\":\"view\"}]",
	ID:  "TokenMessengerV2",
}

// TokenMessengerV2 is an auto generated Go binding around an Ethereum contract.
type TokenMessengerV2 struct {
	abi abi.ABI
}

// GetABI returns the ABI associated with this contract binding.
func (c *TokenMessengerV2) GetABI() abi.ABI {
	return c.abi
}

// NewTokenMessengerV2 creates a new instance of TokenMessengerV2.
func NewTokenMessengerV2() *TokenMessengerV2 {
	parsed, err := TokenMessengerV2MetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &TokenMessengerV2{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *TokenMessengerV2) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackDepositForBurn is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x8e0250ee.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function depositForBurn(uint256 amount, uint32 destinationDomain, bytes32 mintRecipient, address burnToken, bytes32 destinationCaller, uint256 maxFee, uint32 minFinalityThreshold) returns()
func (tokenMessengerV2 *TokenMessengerV2) PackDepositForBurn(amount *big.Int, destinationDomain uint32, mintRecipient [32]byte, burnToken common.Address, destinationCaller [32]byte, maxFee *big.Int, minFinalityThreshold uint32) []byte {
	enc, err := tokenMessengerV2.abi.Pack("depositForBurn", amount, destinationDomain, mintRecipient, burnToken, destinationCaller, maxFee, minFinalityThreshold)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackDepositForBurn is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x8e0250ee.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function depositForBurn(uint256 amount, uint32 destinationDomain, bytes32 mintRecipient, address burnToken, bytes32 destinationCaller, uint256 maxFee, uint32 minFinalityThreshold) returns()
func (tokenMessengerV2 *TokenMessengerV2) TryPackDepositForBurn(amount *big.Int, destinationDomain uint32, mintRecipient [32]byte, burnToken common.Address, destinationCaller [32]byte, maxFee *big.Int, minFinalityThreshold uint32) ([]byte, error) {
	return tokenMessengerV2.abi.Pack("depositForBurn", amount, destinationDomain, mintRecipient, burnToken, destinationCaller, maxFee, minFinalityThreshold)
}

// PackLocalMessageTransmitter is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x2c121921.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function localMessageTransmitter() view returns(address)
func (tokenMessengerV2 *TokenMessengerV2) PackLocalMessageTransmitter() []byte {
	enc, err := tokenMessengerV2.abi.Pack("localMessageTransmitter")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackLocalMessageTransmitter is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x2c121921.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function localMessageTransmitter() view returns(address)
func (tokenMessengerV2 *TokenMessengerV2) TryPackLocalMessageTransmitter() ([]byte, error) {
	return tokenMessengerV2.abi.Pack("localMessageTransmitter")
}

// UnpackLocalMessageTransmitter is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x2c121921.
//
// Solidity: function localMessageTransmitter() view returns(address)
func (tokenMessengerV2 *TokenMessengerV2) UnpackLocalMessageTransmitter(data []byte) (common.Address, error) {
	out, err := tokenMessengerV2.abi.Unpack("localMessageTransmitter", data)
	if err != nil {
		return *new(common.Address), err
	}
	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)
	return out0, nil
}

// PackRemoteTokenMessengers is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x82a5e665.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function remoteTokenMessengers(uint32 ) view returns(bytes32)
func (tokenMessengerV2 *TokenMessengerV2) PackRemoteTokenMessengers(arg0 uint32) []byte {
	enc, err := tokenMessengerV2.abi.Pack("remoteTokenMessengers", arg0)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackRemoteTokenMessengers is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x82a5e665.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function remoteTokenMessengers(uint32 ) view returns(bytes32)
func (tokenMessengerV2 *TokenMessengerV2) TryPackRemoteTokenMessengers(arg0 uint32) ([]byte, error) {
	return tokenMessengerV2.abi.Pack("remoteTokenMessengers", arg0)
}

// UnpackRemoteTokenMessengers is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x82a5e665.
//
// Solidity: function remoteTokenMessengers(uint32 ) view returns(bytes32)
func (tokenMessengerV2 *TokenMessengerV2) UnpackRemoteTokenMessengers(data []byte) ([32]byte, error) {
	out, err := tokenMessengerV2.abi.Unpack("remoteTokenMessengers", data)
	if err != nil {
		return *new([32]byte), err
	}
	out0 := *abi.ConvertType(out[0], new([32]byte)).(*[32]byte)
	return out0, nil
}

// TokenMessengerV2DepositForBurn represents a DepositForBurn event raised by the TokenMessengerV2 contract.
type TokenMessengerV2DepositForBurn struct {
	BurnToken                 common.Address
	Amount                    *big.Int
	Depositor                 common.Address
	MintRecipient             [32]byte
	DestinationDomain         uint32
	DestinationTokenMessenger [32]byte
	DestinationCaller         [32]byte
	MaxFee                    *big.Int
	MinFinalityThreshold      uint32
	HookData                  []byte
	Raw                       *types.Log // Blockchain specific contextual infos
}

const TokenMessengerV2DepositForBurnEventName = "DepositForBurn"

// ContractEventName returns the user-defined event name.
func (TokenMessengerV2DepositForBurn) ContractEventName() string {
	return TokenMessengerV2DepositForBurnEventName
}

// UnpackDepositForBurnEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event DepositForBurn(address indexed burnToken, uint256 amount, address indexed depositor, bytes32 mintRecipient, uint32 destinationDomain, bytes32 destinationTokenMessenger, bytes32 destinationCaller, uint256 maxFee, uint32 indexed minFinalityThreshold, bytes hookData)
func (tokenMessengerV2 *TokenMessengerV2) UnpackDepositForBurnEvent(log *types.Log) (*TokenMessengerV2DepositForBurn, error) {
	event := "DepositForBurn"
	if len(log.Topics) == 0 {
		return nil, bind.ErrNoEventSignature
	}
	if log.Topics[0] != tokenMessengerV2.abi.Events[event].ID {
		return nil, bind.ErrEventSignatureMismatch
	}
	out := new(TokenMessengerV2DepositForBurn)
	if len(log.Data) > 0 {
		if err := tokenMessengerV2.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range tokenMessengerV2.abi.Events[event].Inputs {
		if arg.Indexed {
			indexed = append(indexed, arg)
		}
	}
	if err := abi.ParseTopics(out, indexed, log.Topics[1:]); err != nil {
		return nil, err
	}
	out.Raw = log
	return out, nil
}
