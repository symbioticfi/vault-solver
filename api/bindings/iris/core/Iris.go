// Code generated via abigen V2 - DO NOT EDIT.
// This file is a generated binding and any manual changes will be lost.

package core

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

// Quote is an auto generated low-level Go binding around an user-defined struct.
type Quote struct {
	Borrower        common.Address
	Solver          common.Address
	Receiver        common.Address
	Blm             common.Address
	CollateralToken common.Address
	DebtToken       common.Address
	Collateral      *big.Int
	Debt            *big.Int
	FixedRate       *big.Int
	Duration        *big.Int
	OverdueRate     *big.Int
	OverduePeriod   *big.Int
	Bond            *big.Int
	BondLltv        *big.Int
	VenueBitmap     *big.Int
	VenueId         *big.Int
	Deadline        *big.Int
	Nonce           *big.Int
	Data            []byte
}

// IrisMetaData contains all meta data concerning the Iris contract.
var IrisMetaData = bind.MetaData{
	ABI: "[{\"name\":\"Take\",\"type\":\"event\",\"inputs\":[{\"name\":\"caller\",\"type\":\"address\",\"indexed\":true,\"internalType\":\"address\"},{\"name\":\"pod\",\"type\":\"address\",\"indexed\":true,\"internalType\":\"address\"},{\"name\":\"quote\",\"type\":\"tuple\",\"indexed\":false,\"components\":[{\"name\":\"borrower\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"solver\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"receiver\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"blm\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"collateralToken\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"debtToken\",\"type\":\"address\",\"internalType\":\"address\"},{\"name\":\"collateral\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"debt\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"fixedRate\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"duration\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"overdueRate\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"overduePeriod\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"bond\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"bondLltv\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"venueBitmap\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"venueId\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"deadline\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"nonce\",\"type\":\"uint256\",\"internalType\":\"uint256\"},{\"name\":\"data\",\"type\":\"bytes\",\"internalType\":\"bytes\"}],\"internalType\":\"structQuote\"},{\"name\":\"collateralIndex\",\"type\":\"uint256\",\"indexed\":false,\"internalType\":\"uint256\"},{\"name\":\"debtIndex\",\"type\":\"uint256\",\"indexed\":false,\"internalType\":\"uint256\"}],\"anonymous\":false}]",
	ID:  "Iris",
}

// Iris is an auto generated Go binding around an Ethereum contract.
type Iris struct {
	abi abi.ABI
}

// GetABI returns the ABI associated with this contract binding.
func (c *Iris) GetABI() abi.ABI {
	return c.abi
}

// NewIris creates a new instance of Iris.
func NewIris() *Iris {
	parsed, err := IrisMetaData.ParseABI()
	if err != nil {
		panic(errors.New("invalid ABI: " + err.Error()))
	}
	return &Iris{abi: *parsed}
}

// Instance creates a wrapper for a deployed contract instance at the given address.
// Use this to create the instance object passed to abigen v2 library functions Call, Transact, etc.
func (c *Iris) Instance(backend bind.ContractBackend, addr common.Address) *bind.BoundContract {
	return bind.NewBoundContract(addr, c.abi, backend, backend, backend)
}

// IrisTake represents a Take event raised by the Iris contract.
type IrisTake struct {
	Caller          common.Address
	Pod             common.Address
	Quote           Quote
	CollateralIndex *big.Int
	DebtIndex       *big.Int
	Raw             *types.Log // Blockchain specific contextual infos
}

const IrisTakeEventName = "Take"

// ContractEventName returns the user-defined event name.
func (IrisTake) ContractEventName() string {
	return IrisTakeEventName
}

// UnpackTakeEvent is the Go binding that unpacks the event data emitted
// by contract.
//
// Solidity: event Take(address indexed caller, address indexed pod, (address,address,address,address,address,address,uint256,uint256,uint256,uint256,uint256,uint256,uint256,uint256,uint256,uint256,uint256,uint256,bytes) quote, uint256 collateralIndex, uint256 debtIndex)
func (iris *Iris) UnpackTakeEvent(log *types.Log) (*IrisTake, error) {
	event := "Take"
	if len(log.Topics) == 0 {
		return nil, bind.ErrNoEventSignature
	}
	if log.Topics[0] != iris.abi.Events[event].ID {
		return nil, bind.ErrEventSignatureMismatch
	}
	out := new(IrisTake)
	if len(log.Data) > 0 {
		if err := iris.abi.UnpackIntoInterface(out, event, log.Data); err != nil {
			return nil, err
		}
	}
	var indexed abi.Arguments
	for _, arg := range iris.abi.Events[event].Inputs {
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
