// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package executor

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

// IExecutorCall is an auto generated low-level Go binding around an user-defined struct.
type IExecutorCall struct {
	Target common.Address
	Value  *big.Int
	Data   []byte
}

// IMorphoReactorOrder is an auto generated low-level Go binding around an user-defined struct.
type IMorphoReactorOrder struct {
	Borrower  common.Address
	Filler    common.Address
	MarketId  [32]byte
	AmountIn  *big.Int
	AmountOut *big.Int
	Close     bool
	Nonce     *big.Int
	Deadline  *big.Int
}

// Signature is an auto generated low-level Go binding around an user-defined struct.
type Signature struct {
	V uint8
	R [32]byte
	S [32]byte
}

// LiquidLaneMorphoExecutorMetaData contains all meta data concerning the LiquidLaneMorphoExecutor contract.
var LiquidLaneMorphoExecutorMetaData = bind.MetaData{
	ABI: "[{\"type\":\"constructor\",\"inputs\":[{\"name\":\"reactor\",\"type\":\"address\",\"internalType\":\"address\"}],\"stateMutability\":\"nonpayable\"},{\"type\":\"receive\",\"stateMutability\":\"payable\"},{\"type\":\"function\",\"name\":\"callers\",\"inputs\":[{\"name\":\"\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"outputs\":[{\"name\":\"\",\"type\":\"address\",\"internalType\":\"address\"}],\"stateMutability\":\"view\"},{\"type\":\"function\",\"name\":\"execute\",\"inputs\":[{\"name\":\"order\",\"type\":\"tuple\",\"internalType\":\"structIMorphoReactor.Order\",\"components\":[{\"name\":\"borrower\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"filler\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"marketId\",\"type\":\"bytes32\",\"internalType\":\"Id\"},{\"name\":\"amountIn\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"amountOut\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"close\",\"type\":\"bool\",\"internalType\":\"bool\"},{\"name\":\"nonce\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"deadline\",\"type\":\"uint256\",\"internalType\":\"uint256\"}]},{\"name\":\"signature\",\"type\":\"bytes\",\"internalType\":\"bytes\"},{\"name\":\"authorization\",\"type\":\"tuple\",\"internalType\":\"structSignature\",\"components\":[{\"name\":\"v\",\"type\":\"uint8\",\"internalType\":\"uint8\"},{\"name\":\"r\",\"type\":\"bytes32\",\"internalType\":\"bytes32\"},{\"name\":\"s\",\"type\":\"bytes32\",\"internalType\":\"bytes32\"}]},{\"name\":\"calls\",\"type\":\"tuple[]\",\"internalType\":\"structIExecutor.Call[]\",\"components\":[{\"name\":\"target\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"value\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"data\",\"type\":\"bytes\",\"internalType\":\"bytes\"}]}],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"type\":\"function\",\"name\":\"initialize\",\"inputs\":[{\"name\":\"owner\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"initCallers\",\"type\":\"address[]\",\"internalType\":\"address[]\"}],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"type\":\"function\",\"name\":\"owner\",\"inputs\":[],\"outputs\":[{\"name\":\"\",\"type\":\"address\",\"internalType\":\"address\"}],\"stateMutability\":\"view\"},{\"type\":\"function\",\"name\":\"reactorCallback\",\"inputs\":[{\"name\":\"token\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"callbackData\",\"type\":\"bytes\",\"internalType\":\"bytes\"}],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"type\":\"function\",\"name\":\"renounceOwnership\",\"inputs\":[],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"type\":\"function\",\"name\":\"setCallers\",\"inputs\":[{\"name\":\"newCallers\",\"type\":\"address[]\",\"internalType\":\"address[]\"}],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"type\":\"function\",\"name\":\"transferOwnership\",\"inputs\":[{\"name\":\"newOwner\",\"type\":\"address\",\"internalType\":\"address\"}],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"type\":\"event\",\"name\":\"Initialized\",\"inputs\":[{\"name\":\"version\",\"type\":\"uint64\",\"indexed\":false,\"internalType\":\"uint64\"}],\"anonymous\":false},{\"type\":\"event\",\"name\":\"OwnershipTransferred\",\"inputs\":[{\"name\":\"previousOwner\",\"type\":\"address\",\"indexed\":true,\"internalType\":\"address\"},{\"name\":\"newOwner\",\"type\":\"address\",\"indexed\":true,\"internalType\":\"address\"}],\"anonymous\":false},{\"type\":\"event\",\"name\":\"SetCallers\",\"inputs\":[{\"name\":\"newCallers\",\"type\":\"address[]\",\"indexed\":false,\"internalType\":\"address[]\"}],\"anonymous\":false},{\"type\":\"error\",\"name\":\"AddressEmptyCode\",\"inputs\":[{\"name\":\"target\",\"type\":\"address\",\"internalType\":\"address\"}]},{\"type\":\"error\",\"name\":\"FailedCall\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"InsufficientBalance\",\"inputs\":[{\"name\":\"balance\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"needed\",\"type\":\"uint256\",\"internalType\":\"uint256\"}]},{\"type\":\"error\",\"name\":\"InvalidInitialization\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"NotCaller\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"NotInitializing\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"NotReactor\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"OwnableInvalidOwner\",\"inputs\":[{\"name\":\"owner\",\"type\":\"address\",\"internalType\":\"address\"}]},{\"type\":\"error\",\"name\":\"OwnableUnauthorizedAccount\",\"inputs\":[{\"name\":\"account\",\"type\":\"address\",\"internalType\":\"address\"}]},{\"type\":\"error\",\"name\":\"SafeERC20FailedOperation\",\"inputs\":[{\"name\":\"token\",\"type\":\"address\",\"internalType\":\"address\"}]}]",
	ID:  "LiquidLaneMorphoExecutor",
}

// LiquidLaneMorphoExecutor is an auto generated Go binding around an Ethereum contract.
type LiquidLaneMorphoExecutor struct {
	abi abi.ABI
}

// GetABI returns the ABI associated with this contract binding.
func (c *LiquidLaneMorphoExecutor) GetABI() abi.ABI {
	return c.abi
}

// NewLiquidLaneMorphoExecutor creates a new instance of LiquidLaneMorphoExecutor.
func NewLiquidLaneMorphoExecutor() *LiquidLaneMorphoExecutor {
	parsed, err := LiquidLaneMorphoExecutorMetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &LiquidLaneMorphoExecutor{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *LiquidLaneMorphoExecutor) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackConstructor is the Go binding used to pack the parameters required for
// contract deployment.
//
// Solidity: constructor(address reactor) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) PackConstructor(reactor common.Address) []byte {
	enc, err := liquidLaneMorphoExecutor.abi.Pack("", reactor)
	if err != nil {
		panic(err)
	}
	return enc
}

// PackCallers is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xaa03fa3d.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function callers(uint256 ) view returns(address)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) PackCallers(arg0 *big.Int) []byte {
	enc, err := liquidLaneMorphoExecutor.abi.Pack("callers", arg0)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackCallers is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xaa03fa3d.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function callers(uint256 ) view returns(address)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) TryPackCallers(arg0 *big.Int) ([]byte, error) {
	return liquidLaneMorphoExecutor.abi.Pack("callers", arg0)
}

// UnpackCallers is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xaa03fa3d.
//
// Solidity: function callers(uint256 ) view returns(address)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackCallers(data []byte) (common.Address, error) {
	out, err := liquidLaneMorphoExecutor.abi.Unpack("callers", data)
	if err != nil {
		return *new(common.Address), err
	}
	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)
	return out0, nil
}

// PackExecute is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xfe73d1ca.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function execute((address,address,bytes32,uint256,uint256,bool,uint256,uint256) order, bytes signature, (uint8,bytes32,bytes32) authorization, (address,uint256,bytes)[] calls) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) PackExecute(order IMorphoReactorOrder, signature []byte, authorization Signature, calls []IExecutorCall) []byte {
	enc, err := liquidLaneMorphoExecutor.abi.Pack("execute", order, signature, authorization, calls)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackExecute is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xfe73d1ca.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function execute((address,address,bytes32,uint256,uint256,bool,uint256,uint256) order, bytes signature, (uint8,bytes32,bytes32) authorization, (address,uint256,bytes)[] calls) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) TryPackExecute(order IMorphoReactorOrder, signature []byte, authorization Signature, calls []IExecutorCall) ([]byte, error) {
	return liquidLaneMorphoExecutor.abi.Pack("execute", order, signature, authorization, calls)
}

// PackInitialize is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x946d9204.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function initialize(address owner, address[] initCallers) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) PackInitialize(owner common.Address, initCallers []common.Address) []byte {
	enc, err := liquidLaneMorphoExecutor.abi.Pack("initialize", owner, initCallers)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackInitialize is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x946d9204.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function initialize(address owner, address[] initCallers) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) TryPackInitialize(owner common.Address, initCallers []common.Address) ([]byte, error) {
	return liquidLaneMorphoExecutor.abi.Pack("initialize", owner, initCallers)
}

// PackOwner is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x8da5cb5b.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function owner() view returns(address)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) PackOwner() []byte {
	enc, err := liquidLaneMorphoExecutor.abi.Pack("owner")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackOwner is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x8da5cb5b.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function owner() view returns(address)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) TryPackOwner() ([]byte, error) {
	return liquidLaneMorphoExecutor.abi.Pack("owner")
}

// UnpackOwner is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x8da5cb5b.
//
// Solidity: function owner() view returns(address)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackOwner(data []byte) (common.Address, error) {
	out, err := liquidLaneMorphoExecutor.abi.Unpack("owner", data)
	if err != nil {
		return *new(common.Address), err
	}
	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)
	return out0, nil
}

// PackReactorCallback is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x8831c92a.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function reactorCallback(address token, bytes callbackData) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) PackReactorCallback(token common.Address, callbackData []byte) []byte {
	enc, err := liquidLaneMorphoExecutor.abi.Pack("reactorCallback", token, callbackData)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackReactorCallback is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x8831c92a.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function reactorCallback(address token, bytes callbackData) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) TryPackReactorCallback(token common.Address, callbackData []byte) ([]byte, error) {
	return liquidLaneMorphoExecutor.abi.Pack("reactorCallback", token, callbackData)
}

// PackRenounceOwnership is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x715018a6.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function renounceOwnership() returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) PackRenounceOwnership() []byte {
	enc, err := liquidLaneMorphoExecutor.abi.Pack("renounceOwnership")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackRenounceOwnership is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x715018a6.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function renounceOwnership() returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) TryPackRenounceOwnership() ([]byte, error) {
	return liquidLaneMorphoExecutor.abi.Pack("renounceOwnership")
}

// PackSetCallers is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x43ded848.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function setCallers(address[] newCallers) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) PackSetCallers(newCallers []common.Address) []byte {
	enc, err := liquidLaneMorphoExecutor.abi.Pack("setCallers", newCallers)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackSetCallers is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x43ded848.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function setCallers(address[] newCallers) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) TryPackSetCallers(newCallers []common.Address) ([]byte, error) {
	return liquidLaneMorphoExecutor.abi.Pack("setCallers", newCallers)
}

// PackTransferOwnership is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xf2fde38b.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function transferOwnership(address newOwner) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) PackTransferOwnership(newOwner common.Address) []byte {
	enc, err := liquidLaneMorphoExecutor.abi.Pack("transferOwnership", newOwner)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackTransferOwnership is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xf2fde38b.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function transferOwnership(address newOwner) returns()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) TryPackTransferOwnership(newOwner common.Address) ([]byte, error) {
	return liquidLaneMorphoExecutor.abi.Pack("transferOwnership", newOwner)
}

// LiquidLaneMorphoExecutorInitialized represents a Initialized event raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorInitialized struct {
	Version uint64
	Raw     *types.Log // Blockchain specific contextual infos
}

const LiquidLaneMorphoExecutorInitializedEventName = "Initialized"

// ContractEventName returns the user-defined event name.
func (LiquidLaneMorphoExecutorInitialized) ContractEventName() string {
	return LiquidLaneMorphoExecutorInitializedEventName
}

// UnpackInitializedEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event Initialized(uint64 version)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackInitializedEvent(log *types.Log) (*LiquidLaneMorphoExecutorInitialized, error) {
	event := "Initialized"
	if len(log.Topics) == 0 {
		return nil, bind.ErrNoEventSignature
	}
	if log.Topics[0] != liquidLaneMorphoExecutor.abi.Events[event].ID {
		return nil, bind.ErrEventSignatureMismatch
	}
	out := new(LiquidLaneMorphoExecutorInitialized)
	if len(log.Data) > 0 {
		if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range liquidLaneMorphoExecutor.abi.Events[event].Inputs {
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

// LiquidLaneMorphoExecutorOwnershipTransferred represents a OwnershipTransferred event raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorOwnershipTransferred struct {
	PreviousOwner common.Address
	NewOwner      common.Address
	Raw           *types.Log // Blockchain specific contextual infos
}

const LiquidLaneMorphoExecutorOwnershipTransferredEventName = "OwnershipTransferred"

// ContractEventName returns the user-defined event name.
func (LiquidLaneMorphoExecutorOwnershipTransferred) ContractEventName() string {
	return LiquidLaneMorphoExecutorOwnershipTransferredEventName
}

// UnpackOwnershipTransferredEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event OwnershipTransferred(address indexed previousOwner, address indexed newOwner)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackOwnershipTransferredEvent(log *types.Log) (*LiquidLaneMorphoExecutorOwnershipTransferred, error) {
	event := "OwnershipTransferred"
	if len(log.Topics) == 0 {
		return nil, bind.ErrNoEventSignature
	}
	if log.Topics[0] != liquidLaneMorphoExecutor.abi.Events[event].ID {
		return nil, bind.ErrEventSignatureMismatch
	}
	out := new(LiquidLaneMorphoExecutorOwnershipTransferred)
	if len(log.Data) > 0 {
		if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range liquidLaneMorphoExecutor.abi.Events[event].Inputs {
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

// LiquidLaneMorphoExecutorSetCallers represents a SetCallers event raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorSetCallers struct {
	NewCallers []common.Address
	Raw        *types.Log // Blockchain specific contextual infos
}

const LiquidLaneMorphoExecutorSetCallersEventName = "SetCallers"

// ContractEventName returns the user-defined event name.
func (LiquidLaneMorphoExecutorSetCallers) ContractEventName() string {
	return LiquidLaneMorphoExecutorSetCallersEventName
}

// UnpackSetCallersEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event SetCallers(address[] newCallers)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackSetCallersEvent(log *types.Log) (*LiquidLaneMorphoExecutorSetCallers, error) {
	event := "SetCallers"
	if len(log.Topics) == 0 {
		return nil, bind.ErrNoEventSignature
	}
	if log.Topics[0] != liquidLaneMorphoExecutor.abi.Events[event].ID {
		return nil, bind.ErrEventSignatureMismatch
	}
	out := new(LiquidLaneMorphoExecutorSetCallers)
	if len(log.Data) > 0 {
		if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range liquidLaneMorphoExecutor.abi.Events[event].Inputs {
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

// UnpackError attempts to decode the provided error data using user-defined
// error definitions.
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackError(raw []byte) (any, error) {
	if bytes.Equal(raw[:4], liquidLaneMorphoExecutor.abi.Errors["AddressEmptyCode"].ID.Bytes()[:4]) {
		return liquidLaneMorphoExecutor.UnpackAddressEmptyCodeError(raw[4:])
	}
	if bytes.Equal(raw[:4], liquidLaneMorphoExecutor.abi.Errors["FailedCall"].ID.Bytes()[:4]) {
		return liquidLaneMorphoExecutor.UnpackFailedCallError(raw[4:])
	}
	if bytes.Equal(raw[:4], liquidLaneMorphoExecutor.abi.Errors["InsufficientBalance"].ID.Bytes()[:4]) {
		return liquidLaneMorphoExecutor.UnpackInsufficientBalanceError(raw[4:])
	}
	if bytes.Equal(raw[:4], liquidLaneMorphoExecutor.abi.Errors["InvalidInitialization"].ID.Bytes()[:4]) {
		return liquidLaneMorphoExecutor.UnpackInvalidInitializationError(raw[4:])
	}
	if bytes.Equal(raw[:4], liquidLaneMorphoExecutor.abi.Errors["NotCaller"].ID.Bytes()[:4]) {
		return liquidLaneMorphoExecutor.UnpackNotCallerError(raw[4:])
	}
	if bytes.Equal(raw[:4], liquidLaneMorphoExecutor.abi.Errors["NotInitializing"].ID.Bytes()[:4]) {
		return liquidLaneMorphoExecutor.UnpackNotInitializingError(raw[4:])
	}
	if bytes.Equal(raw[:4], liquidLaneMorphoExecutor.abi.Errors["NotReactor"].ID.Bytes()[:4]) {
		return liquidLaneMorphoExecutor.UnpackNotReactorError(raw[4:])
	}
	if bytes.Equal(raw[:4], liquidLaneMorphoExecutor.abi.Errors["OwnableInvalidOwner"].ID.Bytes()[:4]) {
		return liquidLaneMorphoExecutor.UnpackOwnableInvalidOwnerError(raw[4:])
	}
	if bytes.Equal(raw[:4], liquidLaneMorphoExecutor.abi.Errors["OwnableUnauthorizedAccount"].ID.Bytes()[:4]) {
		return liquidLaneMorphoExecutor.UnpackOwnableUnauthorizedAccountError(raw[4:])
	}
	if bytes.Equal(raw[:4], liquidLaneMorphoExecutor.abi.Errors["SafeERC20FailedOperation"].ID.Bytes()[:4]) {
		return liquidLaneMorphoExecutor.UnpackSafeERC20FailedOperationError(raw[4:])
	}
	return nil, errors.New("Unknown error")
}

// LiquidLaneMorphoExecutorAddressEmptyCode represents a AddressEmptyCode error raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorAddressEmptyCode struct {
	Target common.Address
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error AddressEmptyCode(address target)
func LiquidLaneMorphoExecutorAddressEmptyCodeErrorID() common.Hash {
	return common.HexToHash("0x9996b315c842ff135b8fc4a08ad5df1c344efbc03d2687aecc0678050d2aac89")
}

// UnpackAddressEmptyCodeError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error AddressEmptyCode(address target)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackAddressEmptyCodeError(raw []byte) (*LiquidLaneMorphoExecutorAddressEmptyCode, error) {
	out := new(LiquidLaneMorphoExecutorAddressEmptyCode)
	if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, "AddressEmptyCode", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// LiquidLaneMorphoExecutorFailedCall represents a FailedCall error raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorFailedCall struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error FailedCall()
func LiquidLaneMorphoExecutorFailedCallErrorID() common.Hash {
	return common.HexToHash("0xd6bda27508c0fb6d8a39b4b122878dab26f731a7d4e4abe711dd3731899052a4")
}

// UnpackFailedCallError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error FailedCall()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackFailedCallError(raw []byte) (*LiquidLaneMorphoExecutorFailedCall, error) {
	out := new(LiquidLaneMorphoExecutorFailedCall)
	if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, "FailedCall", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// LiquidLaneMorphoExecutorInsufficientBalance represents a InsufficientBalance error raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorInsufficientBalance struct {
	Balance *big.Int
	Needed  *big.Int
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error InsufficientBalance(uint256 balance, uint256 needed)
func LiquidLaneMorphoExecutorInsufficientBalanceErrorID() common.Hash {
	return common.HexToHash("0xcf4791818fba6e019216eb4864093b4947f674afada5d305e57d598b641dad1d")
}

// UnpackInsufficientBalanceError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error InsufficientBalance(uint256 balance, uint256 needed)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackInsufficientBalanceError(raw []byte) (*LiquidLaneMorphoExecutorInsufficientBalance, error) {
	out := new(LiquidLaneMorphoExecutorInsufficientBalance)
	if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, "InsufficientBalance", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// LiquidLaneMorphoExecutorInvalidInitialization represents a InvalidInitialization error raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorInvalidInitialization struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error InvalidInitialization()
func LiquidLaneMorphoExecutorInvalidInitializationErrorID() common.Hash {
	return common.HexToHash("0xf92ee8a957075833165f68c320933b1a1294aafc84ee6e0dd3fb178008f9aaf5")
}

// UnpackInvalidInitializationError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error InvalidInitialization()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackInvalidInitializationError(raw []byte) (*LiquidLaneMorphoExecutorInvalidInitialization, error) {
	out := new(LiquidLaneMorphoExecutorInvalidInitialization)
	if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, "InvalidInitialization", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// LiquidLaneMorphoExecutorNotCaller represents a NotCaller error raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorNotCaller struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error NotCaller()
func LiquidLaneMorphoExecutorNotCallerErrorID() common.Hash {
	return common.HexToHash("0x16c618d80989492b64dbf0ed90935e3959f670b9b9d57385b45d00c0d1cdedf9")
}

// UnpackNotCallerError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error NotCaller()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackNotCallerError(raw []byte) (*LiquidLaneMorphoExecutorNotCaller, error) {
	out := new(LiquidLaneMorphoExecutorNotCaller)
	if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, "NotCaller", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// LiquidLaneMorphoExecutorNotInitializing represents a NotInitializing error raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorNotInitializing struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error NotInitializing()
func LiquidLaneMorphoExecutorNotInitializingErrorID() common.Hash {
	return common.HexToHash("0xd7e6bcf8597daa127dc9f0048d2f08d5ef140a2cb659feabd700beff1f7a8302")
}

// UnpackNotInitializingError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error NotInitializing()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackNotInitializingError(raw []byte) (*LiquidLaneMorphoExecutorNotInitializing, error) {
	out := new(LiquidLaneMorphoExecutorNotInitializing)
	if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, "NotInitializing", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// LiquidLaneMorphoExecutorNotReactor represents a NotReactor error raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorNotReactor struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error NotReactor()
func LiquidLaneMorphoExecutorNotReactorErrorID() common.Hash {
	return common.HexToHash("0x73f7fe5f826382662fca59946d03ef1eeb4c9e934f9b5911fe3582eee63054f6")
}

// UnpackNotReactorError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error NotReactor()
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackNotReactorError(raw []byte) (*LiquidLaneMorphoExecutorNotReactor, error) {
	out := new(LiquidLaneMorphoExecutorNotReactor)
	if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, "NotReactor", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// LiquidLaneMorphoExecutorOwnableInvalidOwner represents a OwnableInvalidOwner error raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorOwnableInvalidOwner struct {
	Owner common.Address
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error OwnableInvalidOwner(address owner)
func LiquidLaneMorphoExecutorOwnableInvalidOwnerErrorID() common.Hash {
	return common.HexToHash("0x1e4fbdf7f3ef8bcaa855599e3abf48b232380f183f08f6f813d9ffa5bd585188")
}

// UnpackOwnableInvalidOwnerError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error OwnableInvalidOwner(address owner)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackOwnableInvalidOwnerError(raw []byte) (*LiquidLaneMorphoExecutorOwnableInvalidOwner, error) {
	out := new(LiquidLaneMorphoExecutorOwnableInvalidOwner)
	if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, "OwnableInvalidOwner", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// LiquidLaneMorphoExecutorOwnableUnauthorizedAccount represents a OwnableUnauthorizedAccount error raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorOwnableUnauthorizedAccount struct {
	Account common.Address
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error OwnableUnauthorizedAccount(address account)
func LiquidLaneMorphoExecutorOwnableUnauthorizedAccountErrorID() common.Hash {
	return common.HexToHash("0x118cdaa7a341953d1887a2245fd6665d741c67c8c50581daa59e1d03373fa188")
}

// UnpackOwnableUnauthorizedAccountError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error OwnableUnauthorizedAccount(address account)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackOwnableUnauthorizedAccountError(raw []byte) (*LiquidLaneMorphoExecutorOwnableUnauthorizedAccount, error) {
	out := new(LiquidLaneMorphoExecutorOwnableUnauthorizedAccount)
	if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, "OwnableUnauthorizedAccount", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// LiquidLaneMorphoExecutorSafeERC20FailedOperation represents a SafeERC20FailedOperation error raised by the LiquidLaneMorphoExecutor contract.
type LiquidLaneMorphoExecutorSafeERC20FailedOperation struct {
	Token common.Address
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error SafeERC20FailedOperation(address token)
func LiquidLaneMorphoExecutorSafeERC20FailedOperationErrorID() common.Hash {
	return common.HexToHash("0x5274afe73c98b4749fc91ffae6b7b574e7842cb2144a159e9377a5f20b32edf9")
}

// UnpackSafeERC20FailedOperationError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error SafeERC20FailedOperation(address token)
func (liquidLaneMorphoExecutor *LiquidLaneMorphoExecutor) UnpackSafeERC20FailedOperationError(raw []byte) (*LiquidLaneMorphoExecutorSafeERC20FailedOperation, error) {
	out := new(LiquidLaneMorphoExecutorSafeERC20FailedOperation)
	if err := liquidLaneMorphoExecutor.abi.UnpackIntoInterface(out, "SafeERC20FailedOperation", raw); err != nil {
		return nil, err
	}
	return out, nil
}
