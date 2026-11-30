package chain

import (
	"bytes"
	"context"
	"slices"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/rpc"
	"golang.org/x/sync/errgroup"
)

type simulationCall struct {
	Status     hexutil.Uint64  `json:"status"`
	GasUsed    hexutil.Uint64  `json:"gasUsed"`
	ReturnData hexutil.Bytes   `json:"returnData"`
	Logs       []simulationLog `json:"logs"`
}

type simulationLog struct {
	Address common.Address `json:"address"`
	Topics  []common.Hash  `json:"topics"`
	Data    hexutil.Bytes  `json:"data"`
}

// OptimizedAccessList compares the plain and listed calls at the same parent.
// Unsupported RPC methods or a costly, divergent or failed replay use the plain transaction.
func (c *Client) OptimizedAccessList(ctx context.Context, msg ethereum.CallMsg, head *types.Header) types.AccessList {
	at := rpc.BlockNumberOrHashWithHash(head.Hash(), true)
	base := estimateGasArg(msg)
	base["maxFeePerGas"], base["maxPriorityFeePerGas"] = (*hexutil.Big)(msg.GasFeeCap), (*hexutil.Big)(msg.GasTipCap)
	var generated struct {
		AccessList types.AccessList `json:"accessList"`
		Error      string           `json:"error"`
	}
	client := c.Client.Client()
	if err := client.CallContext(ctx, &generated, "eth_createAccessList", base, at); err != nil || generated.Error != "" || len(generated.AccessList) == 0 {
		return nil
	}

	listed := estimateGasArg(msg)
	listed["maxFeePerGas"], listed["maxPriorityFeePerGas"] = base["maxFeePerGas"], base["maxPriorityFeePerGas"]
	listed["accessList"] = generated.AccessList
	var variants [2]simulationCall
	group, probe := errgroup.WithContext(ctx)
	for i, arg := range [2]map[string]any{base, listed} {
		group.Go(func() error {
			var blocks []struct {
				Calls []simulationCall `json:"calls"`
			}
			request := map[string]any{
				"blockStateCalls": []map[string]any{{"calls": []map[string]any{arg}}},
			}
			err := client.CallContext(probe, &blocks, "eth_simulateV1", request, at)
			if err == nil && len(blocks) == 1 && len(blocks[0].Calls) == 1 {
				variants[i] = blocks[0].Calls[0]
			}
			return err
		})
	}
	if group.Wait() != nil || !cheaperAccessList(variants[0], variants[1]) {
		return nil
	}
	return generated.AccessList
}

func cheaperAccessList(base, listed simulationCall) bool {
	return base.Status == 1 && listed.Status == 1 && listed.GasUsed > 0 && listed.GasUsed < base.GasUsed &&
		bytes.Equal(base.ReturnData, listed.ReturnData) &&
		slices.EqualFunc(base.Logs, listed.Logs, func(a, b simulationLog) bool {
			return a.Address == b.Address && slices.Equal(a.Topics, b.Topics) && bytes.Equal(a.Data, b.Data)
		})
}
