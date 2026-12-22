// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package reactor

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

// IMorphoReactorMetaData contains all meta data concerning the IMorphoReactor contract.
var IMorphoReactorMetaData = bind.MetaData{
	ABI: "[{\"type\":\"function\",\"name\":\"MORPHO\",\"inputs\":[],\"outputs\":[{\"name\":\"\",\"type\":\"address\",\"internalType\":\"contractIMorpho\"}],\"stateMutability\":\"view\"},{\"type\":\"function\",\"name\":\"execute\",\"inputs\":[{\"name\":\"order\",\"type\":\"tuple\",\"internalType\":\"structIMorphoReactor.Order\",\"components\":[{\"name\":\"borrower\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"filler\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"marketId\",\"type\":\"bytes32\",\"internalType\":\"Id\"},{\"name\":\"amountIn\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"amountOut\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"close\",\"type\":\"bool\",\"internalType\":\"bool\"},{\"name\":\"nonce\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"deadline\",\"type\":\"uint256\",\"internalType\":\"uint256\"}]},{\"name\":\"signature\",\"type\":\"bytes\",\"internalType\":\"bytes\"},{\"name\":\"authorization\",\"type\":\"tuple\",\"internalType\":\"structSignature\",\"components\":[{\"name\":\"v\",\"type\":\"uint8\",\"internalType\":\"uint8\"},{\"name\":\"r\",\"type\":\"bytes32\",\"internalType\":\"bytes32\"},{\"name\":\"s\",\"type\":\"bytes32\",\"internalType\":\"bytes32\"}]},{\"name\":\"callbackData\",\"type\":\"bytes\",\"internalType\":\"bytes\"}],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"type\":\"function\",\"name\":\"invalidateNonce\",\"inputs\":[{\"name\":\"marketId\",\"type\":\"bytes32\",\"internalType\":\"Id\"},{\"name\":\"nonce\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"outputs\":[],\"stateMutability\":\"nonpayable\"},{\"type\":\"function\",\"name\":\"nonces\",\"inputs\":[{\"name\":\"borrower\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"marketId\",\"type\":\"bytes32\",\"internalType\":\"Id\"}],\"outputs\":[{\"name\":\"\",\"type\":\"uint256\",\"internalType\":\"uint256\"}],\"stateMutability\":\"view\"},{\"type\":\"event\",\"name\":\"InvalidateNonce\",\"inputs\":[{\"name\":\"borrower\",\"type\":\"address\",\"indexed\":true,\"internalType\":\"address\"},{\"name\":\"marketId\",\"type\":\"bytes32\",\"indexed\":true,\"internalType\":\"Id\"},{\"name\":\"nonce\",\"type\":\"uint256\",\"indexed\":false,\"internalType\":\"uint256\"}],\"anonymous\":false},{\"type\":\"event\",\"name\":\"Repay\",\"inputs\":[{\"name\":\"orderHash\",\"type\":\"bytes32\",\"indexed\":true,\"internalType\":\"bytes32\"},{\"name\":\"borrower\",\"type\":\"address\",\"indexed\":true,\"internalType\":\"address\"},{\"name\":\"marketId\",\"type\":\"bytes32\",\"indexed\":true,\"internalType\":\"Id\"},{\"name\":\"nonce\",\"type\":\"uint256\",\"indexed\":false,\"internalType\":\"uint256\"},{\"name\":\"filler\",\"type\":\"address\",\"indexed\":false,\"internalType\":\"address\"},{\"name\":\"payout\",\"type\":\"uint256\",\"indexed\":false,\"internalType\":\"uint256\"},{\"name\":\"repaid\",\"type\":\"uint256\",\"indexed\":false,\"internalType\":\"uint256\"}],\"anonymous\":false},{\"type\":\"error\",\"name\":\"ExpiredOrder\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"InsufficientOutput\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"InvalidNonce\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"InvalidSignature\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"NotFiller\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"NotMorpho\",\"inputs\":[]},{\"type\":\"error\",\"name\":\"NotRepaid\",\"inputs\":[]}]",
	ID:  "IMorphoReactor",
}

// IMorphoReactor is an auto generated Go binding around an Ethereum contract.
type IMorphoReactor struct {
	abi abi.ABI
}

// GetABI returns the ABI associated with this contract binding.
func (c *IMorphoReactor) GetABI() abi.ABI {
	return c.abi
}

// NewIMorphoReactor creates a new instance of IMorphoReactor.
func NewIMorphoReactor() *IMorphoReactor {
	parsed, err := IMorphoReactorMetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &IMorphoReactor{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *IMorphoReactor) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// PackMORPHO is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x3acb5624.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function MORPHO() view returns(address)
func (iMorphoReactor *IMorphoReactor) PackMORPHO() []byte {
	enc, err := iMorphoReactor.abi.Pack("MORPHO")
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackMORPHO is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x3acb5624.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function MORPHO() view returns(address)
func (iMorphoReactor *IMorphoReactor) TryPackMORPHO() ([]byte, error) {
	return iMorphoReactor.abi.Pack("MORPHO")
}

// UnpackMORPHO is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0x3acb5624.
//
// Solidity: function MORPHO() view returns(address)
func (iMorphoReactor *IMorphoReactor) UnpackMORPHO(data []byte) (common.Address, error) {
	out, err := iMorphoReactor.abi.Unpack("MORPHO", data)
	if err != nil {
		return *new(common.Address), err
	}
	out0 := *abi.ConvertType(out[0], new(common.Address)).(*common.Address)
	return out0, nil
}

// PackExecute is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xf2114ef9.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function execute((address,address,bytes32,uint256,uint256,bool,uint256,uint256) order, bytes signature, (uint8,bytes32,bytes32) authorization, bytes callbackData) returns()
func (iMorphoReactor *IMorphoReactor) PackExecute(order IMorphoReactorOrder, signature []byte, authorization Signature, callbackData []byte) []byte {
	enc, err := iMorphoReactor.abi.Pack("execute", order, signature, authorization, callbackData)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackExecute is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xf2114ef9.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function execute((address,address,bytes32,uint256,uint256,bool,uint256,uint256) order, bytes signature, (uint8,bytes32,bytes32) authorization, bytes callbackData) returns()
func (iMorphoReactor *IMorphoReactor) TryPackExecute(order IMorphoReactorOrder, signature []byte, authorization Signature, callbackData []byte) ([]byte, error) {
	return iMorphoReactor.abi.Pack("execute", order, signature, authorization, callbackData)
}

// PackInvalidateNonce is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x5847b7c3.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function invalidateNonce(bytes32 marketId, uint256 nonce) returns()
func (iMorphoReactor *IMorphoReactor) PackInvalidateNonce(marketId [32]byte, nonce *big.Int) []byte {
	enc, err := iMorphoReactor.abi.Pack("invalidateNonce", marketId, nonce)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackInvalidateNonce is the Go binding used to pack the parameters required for calling
// the contract method with ID 0x5847b7c3.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function invalidateNonce(bytes32 marketId, uint256 nonce) returns()
func (iMorphoReactor *IMorphoReactor) TryPackInvalidateNonce(marketId [32]byte, nonce *big.Int) ([]byte, error) {
	return iMorphoReactor.abi.Pack("invalidateNonce", marketId, nonce)
}

// PackNonces is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xd7233651.  This method will panic if any
// invalid/nil inputs are passed.
//
// Solidity: function nonces(address borrower, bytes32 marketId) view returns(uint256)
func (iMorphoReactor *IMorphoReactor) PackNonces(borrower common.Address, marketId [32]byte) []byte {
	enc, err := iMorphoReactor.abi.Pack("nonces", borrower, marketId)
	if err != nil {
		panic(err)
	}
	return enc
}

// TryPackNonces is the Go binding used to pack the parameters required for calling
// the contract method with ID 0xd7233651.  This method will return an error
// if any inputs are invalid/nil.
//
// Solidity: function nonces(address borrower, bytes32 marketId) view returns(uint256)
func (iMorphoReactor *IMorphoReactor) TryPackNonces(borrower common.Address, marketId [32]byte) ([]byte, error) {
	return iMorphoReactor.abi.Pack("nonces", borrower, marketId)
}

// UnpackNonces is the Go binding that unpacks the parameters returned
// from invoking the contract method with ID 0xd7233651.
//
// Solidity: function nonces(address borrower, bytes32 marketId) view returns(uint256)
func (iMorphoReactor *IMorphoReactor) UnpackNonces(data []byte) (*big.Int, error) {
	out, err := iMorphoReactor.abi.Unpack("nonces", data)
	if err != nil {
		return new(big.Int), err
	}
	out0 := abi.ConvertType(out[0], new(big.Int)).(*big.Int)
	return out0, nil
}

// IMorphoReactorInvalidateNonce represents a InvalidateNonce event raised by the IMorphoReactor contract.
type IMorphoReactorInvalidateNonce struct {
	Borrower common.Address
	MarketId [32]byte
	Nonce    *big.Int
	Raw      *types.Log // Blockchain specific contextual infos
}

const IMorphoReactorInvalidateNonceEventName = "InvalidateNonce"

// ContractEventName returns the user-defined event name.
func (IMorphoReactorInvalidateNonce) ContractEventName() string {
	return IMorphoReactorInvalidateNonceEventName
}

// UnpackInvalidateNonceEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event InvalidateNonce(address indexed borrower, bytes32 indexed marketId, uint256 nonce)
func (iMorphoReactor *IMorphoReactor) UnpackInvalidateNonceEvent(log *types.Log) (*IMorphoReactorInvalidateNonce, error) {
	event := "InvalidateNonce"
	if len(log.Topics) == 0 {
		return nil, bind.ErrNoEventSignature
	}
	if log.Topics[0] != iMorphoReactor.abi.Events[event].ID {
		return nil, bind.ErrEventSignatureMismatch
	}
	out := new(IMorphoReactorInvalidateNonce)
	if len(log.Data) > 0 {
		if err := iMorphoReactor.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range iMorphoReactor.abi.Events[event].Inputs {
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

// IMorphoReactorRepay represents a Repay event raised by the IMorphoReactor contract.
type IMorphoReactorRepay struct {
	OrderHash [32]byte
	Borrower  common.Address
	MarketId  [32]byte
	Nonce     *big.Int
	Filler    common.Address
	Payout    *big.Int
	Repaid    *big.Int
	Raw       *types.Log // Blockchain specific contextual infos
}

const IMorphoReactorRepayEventName = "Repay"

// ContractEventName returns the user-defined event name.
func (IMorphoReactorRepay) ContractEventName() string {
	return IMorphoReactorRepayEventName
}

// UnpackRepayEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event Repay(bytes32 indexed orderHash, address indexed borrower, bytes32 indexed marketId, uint256 nonce, address filler, uint256 payout, uint256 repaid)
func (iMorphoReactor *IMorphoReactor) UnpackRepayEvent(log *types.Log) (*IMorphoReactorRepay, error) {
	event := "Repay"
	if len(log.Topics) == 0 {
		return nil, bind.ErrNoEventSignature
	}
	if log.Topics[0] != iMorphoReactor.abi.Events[event].ID {
		return nil, bind.ErrEventSignatureMismatch
	}
	out := new(IMorphoReactorRepay)
	if len(log.Data) > 0 {
		if err := iMorphoReactor.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range iMorphoReactor.abi.Events[event].Inputs {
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
func (iMorphoReactor *IMorphoReactor) UnpackError(raw []byte) (any, error) {
	if bytes.Equal(raw[:4], iMorphoReactor.abi.Errors["ExpiredOrder"].ID.Bytes()[:4]) {
		return iMorphoReactor.UnpackExpiredOrderError(raw[4:])
	}
	if bytes.Equal(raw[:4], iMorphoReactor.abi.Errors["InsufficientOutput"].ID.Bytes()[:4]) {
		return iMorphoReactor.UnpackInsufficientOutputError(raw[4:])
	}
	if bytes.Equal(raw[:4], iMorphoReactor.abi.Errors["InvalidNonce"].ID.Bytes()[:4]) {
		return iMorphoReactor.UnpackInvalidNonceError(raw[4:])
	}
	if bytes.Equal(raw[:4], iMorphoReactor.abi.Errors["InvalidSignature"].ID.Bytes()[:4]) {
		return iMorphoReactor.UnpackInvalidSignatureError(raw[4:])
	}
	if bytes.Equal(raw[:4], iMorphoReactor.abi.Errors["NotFiller"].ID.Bytes()[:4]) {
		return iMorphoReactor.UnpackNotFillerError(raw[4:])
	}
	if bytes.Equal(raw[:4], iMorphoReactor.abi.Errors["NotMorpho"].ID.Bytes()[:4]) {
		return iMorphoReactor.UnpackNotMorphoError(raw[4:])
	}
	if bytes.Equal(raw[:4], iMorphoReactor.abi.Errors["NotRepaid"].ID.Bytes()[:4]) {
		return iMorphoReactor.UnpackNotRepaidError(raw[4:])
	}
	return nil, errors.New("Unknown error")
}

// IMorphoReactorExpiredOrder represents a ExpiredOrder error raised by the IMorphoReactor contract.
type IMorphoReactorExpiredOrder struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error ExpiredOrder()
func IMorphoReactorExpiredOrderErrorID() common.Hash {
	return common.HexToHash("0x45fa2d0669adab3d2b8b4be63fde1e9674e767da5b1d1ccd0e64e7de5f190f08")
}

// UnpackExpiredOrderError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error ExpiredOrder()
func (iMorphoReactor *IMorphoReactor) UnpackExpiredOrderError(raw []byte) (*IMorphoReactorExpiredOrder, error) {
	out := new(IMorphoReactorExpiredOrder)
	if err := iMorphoReactor.abi.UnpackIntoInterface(out, "ExpiredOrder", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// IMorphoReactorInsufficientOutput represents a InsufficientOutput error raised by the IMorphoReactor contract.
type IMorphoReactorInsufficientOutput struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error InsufficientOutput()
func IMorphoReactorInsufficientOutputErrorID() common.Hash {
	return common.HexToHash("0xbb2875c3574c14b194fbf373bd0bc7b5267770c1855b6f7cd504981104fcd67a")
}

// UnpackInsufficientOutputError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error InsufficientOutput()
func (iMorphoReactor *IMorphoReactor) UnpackInsufficientOutputError(raw []byte) (*IMorphoReactorInsufficientOutput, error) {
	out := new(IMorphoReactorInsufficientOutput)
	if err := iMorphoReactor.abi.UnpackIntoInterface(out, "InsufficientOutput", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// IMorphoReactorInvalidNonce represents a InvalidNonce error raised by the IMorphoReactor contract.
type IMorphoReactorInvalidNonce struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error InvalidNonce()
func IMorphoReactorInvalidNonceErrorID() common.Hash {
	return common.HexToHash("0x756688fec2871909d72599c334b663ffcc94654c438569966c7fd3ab3a351f34")
}

// UnpackInvalidNonceError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error InvalidNonce()
func (iMorphoReactor *IMorphoReactor) UnpackInvalidNonceError(raw []byte) (*IMorphoReactorInvalidNonce, error) {
	out := new(IMorphoReactorInvalidNonce)
	if err := iMorphoReactor.abi.UnpackIntoInterface(out, "InvalidNonce", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// IMorphoReactorInvalidSignature represents a InvalidSignature error raised by the IMorphoReactor contract.
type IMorphoReactorInvalidSignature struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error InvalidSignature()
func IMorphoReactorInvalidSignatureErrorID() common.Hash {
	return common.HexToHash("0x8baa579fce362245063d36f11747a89dd489c54795634fc673cc0e0db51fedc5")
}

// UnpackInvalidSignatureError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error InvalidSignature()
func (iMorphoReactor *IMorphoReactor) UnpackInvalidSignatureError(raw []byte) (*IMorphoReactorInvalidSignature, error) {
	out := new(IMorphoReactorInvalidSignature)
	if err := iMorphoReactor.abi.UnpackIntoInterface(out, "InvalidSignature", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// IMorphoReactorNotFiller represents a NotFiller error raised by the IMorphoReactor contract.
type IMorphoReactorNotFiller struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error NotFiller()
func IMorphoReactorNotFillerErrorID() common.Hash {
	return common.HexToHash("0x125e9743cde677b3436acceb427e4915633d84f28ddf586be82f36a2c70ef895")
}

// UnpackNotFillerError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error NotFiller()
func (iMorphoReactor *IMorphoReactor) UnpackNotFillerError(raw []byte) (*IMorphoReactorNotFiller, error) {
	out := new(IMorphoReactorNotFiller)
	if err := iMorphoReactor.abi.UnpackIntoInterface(out, "NotFiller", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// IMorphoReactorNotMorpho represents a NotMorpho error raised by the IMorphoReactor contract.
type IMorphoReactorNotMorpho struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error NotMorpho()
func IMorphoReactorNotMorphoErrorID() common.Hash {
	return common.HexToHash("0xe51b512366538cee8c853e063e54221c196d4d7f44b7cc806f3763062d129db9")
}

// UnpackNotMorphoError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error NotMorpho()
func (iMorphoReactor *IMorphoReactor) UnpackNotMorphoError(raw []byte) (*IMorphoReactorNotMorpho, error) {
	out := new(IMorphoReactorNotMorpho)
	if err := iMorphoReactor.abi.UnpackIntoInterface(out, "NotMorpho", raw); err != nil {
		return nil, err
	}
	return out, nil
}

// IMorphoReactorNotRepaid represents a NotRepaid error raised by the IMorphoReactor contract.
type IMorphoReactorNotRepaid struct {
}

// ErrorID returns the hash of canonical representation of the error's signature.
//
// Solidity: error NotRepaid()
func IMorphoReactorNotRepaidErrorID() common.Hash {
	return common.HexToHash("0xbdce25bb2da6246c2994c3eff48dc5dd9b37b051fe0232c18203526e4feab3cf")
}

// UnpackNotRepaidError is the Go binding used to decode the provided
// error data into the corresponding Go error struct.
//
// Solidity: error NotRepaid()
func (iMorphoReactor *IMorphoReactor) UnpackNotRepaidError(raw []byte) (*IMorphoReactorNotRepaid, error) {
	out := new(IMorphoReactorNotRepaid)
	if err := iMorphoReactor.abi.UnpackIntoInterface(out, "NotRepaid", raw); err != nil {
		return nil, err
	}
	return out, nil
}
