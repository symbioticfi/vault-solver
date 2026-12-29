package morpho

import (
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/crypto"

	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
)

const (
	domainType  = "EIP712Domain(string name,string version,uint256 chainId,address verifyingContract)"
	callType    = "Call(address target,uint256 value,bytes data)"
	executeType = "Execute(Call[] calls,uint256 deadline)" + callType
	outputType  = "Output(address token,uint256 amount,address recipient)"
	requestType = "Request(address tokenIn,uint256 amountIn,Output[] outputs,uint256 deadline,uint256 nonce,address protocol)"
	orderType   = "Order(Request request,bytes swapperSignature,address swapper,address filler,Output[] outputs)" + outputType + requestType
)

// executeDigest is what a caller of the Executor signs for calls that anyone can run until the deadline.
func executeDigest(filler common.Address, calls []executor.IExecutorCall, deadline *big.Int) common.Hash {
	hashes := make([]common.Hash, len(calls))
	for i, call := range calls {
		hashes[i] = hashStruct(callType, address(call.Target), common.BigToHash(call.Value), crypto.Keccak256Hash(call.Data))
	}
	return digest("Executor", "1", filler, hashStruct(executeType, hashWords(hashes), common.BigToHash(deadline)))
}

// reactorDigest is what the swapper signs for a request, and the protocol for an order.
func reactorDigest(reactor common.Address, structHash common.Hash) common.Hash {
	return digest("Reactor", "1", reactor, structHash)
}

func requestHash(request executor.IReactorRequest) common.Hash {
	return hashStruct(requestType+outputType, address(request.TokenIn), common.BigToHash(request.AmountIn), outputsHash(request.Outputs),
		common.BigToHash(request.Deadline), common.BigToHash(request.Nonce), address(request.Protocol))
}

func reactorOrderHash(order executor.IReactorOrder) common.Hash {
	return hashStruct(orderType, requestHash(order.Request), crypto.Keccak256Hash(order.SwapperSignature),
		address(order.Swapper), address(order.Filler), outputsHash(order.Outputs))
}

func outputsHash(outputs []executor.IReactorOutput) common.Hash {
	hashes := make([]common.Hash, len(outputs))
	for i, output := range outputs {
		hashes[i] = hashStruct(outputType, address(output.Token), common.BigToHash(output.Amount), address(output.Recipient))
	}
	return hashWords(hashes)
}

func digest(name, version string, verifyingContract common.Address, structHash common.Hash) common.Hash {
	domain := hashStruct(domainType, crypto.Keccak256Hash([]byte(name)), crypto.Keccak256Hash([]byte(version)),
		common.BigToHash(big.NewInt(ChainID)), address(verifyingContract))
	return crypto.Keccak256Hash([]byte{0x19, 0x01}, domain[:], structHash[:])
}

func hashStruct(encodedType string, words ...common.Hash) common.Hash {
	return hashWords(append([]common.Hash{crypto.Keccak256Hash([]byte(encodedType))}, words...))
}

func hashWords(words []common.Hash) common.Hash {
	encoded := make([]byte, 0, len(words)*common.HashLength)
	for _, word := range words {
		encoded = append(encoded, word[:]...)
	}
	return crypto.Keccak256Hash(encoded)
}

func address(a common.Address) common.Hash { return common.BytesToHash(a[:]) }
