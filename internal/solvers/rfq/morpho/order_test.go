package morpho

import (
	"bytes"
	"math/big"
	"slices"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"

	"github.com/symbioticfi/vault-solver/api/bindings/morpho/executor"
	rfqexecutor "github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
)

func TestParseOrderRequiresTheSignedSale(t *testing.T) {
	borrower, morphoExecutor, other := common.HexToAddress("0x51"), common.HexToAddress("0x78"), common.HexToAddress("0x79")
	want := executorBinding.PackExecute(executor.IMorphoReactorOrder{
		Borrower: borrower, Filler: morphoExecutor, MarketId: [32]byte{0x77}, AmountIn: big.NewInt(123),
		AmountOut: big.NewInt(456), Close: true, Nonce: big.NewInt(2), Deadline: big.NewInt(100),
	}, []byte{0x81}, executor.Signature{V: 27, R: [32]byte{3}, S: [32]byte{4}}, nil)
	type input struct {
		encoded        []byte
		order          rfqexecutor.IReactorOrder
		award          *big.Int
		morphoExecutor common.Address
	}
	for _, tc := range []struct {
		name   string
		mutate func(*input)
		want   string
	}{
		{"match", func(*input) {}, ""},
		{"not configured", func(in *input) { in.morphoExecutor = common.Address{} }, "morphoExecutor is not configured"},
		{"truncated", func(in *input) { in.encoded = in.encoded[:320] }, "decode morphoOrder"},
		{"filler", func(in *input) { in.morphoExecutor = other }, "filler"},
		{"borrower", func(in *input) { in.order.Swapper = other }, "borrower"},
		{"input", func(in *input) { in.order.Request.AmountIn = big.NewInt(124) }, "amountIn"},
		{"output", func(in *input) { in.order.Request.Outputs[0].Amount = big.NewInt(455) }, "amountOut 456 is not"},
		{"output token", func(in *input) { in.order.Request.Outputs[0].Token = other }, "exactly one output"},
		{"two outputs", func(in *input) { in.order.Request.Outputs = append(in.order.Request.Outputs, in.order.Outputs...) }, "exactly one output"},
		{"deadline", func(in *input) { in.order.Request.Deadline = big.NewInt(101) }, "deadline"},
		{"award", func(in *input) { in.award = big.NewInt(455) }, "pays 455 below"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			output := rfqexecutor.IReactorOutput{Token: common.HexToAddress("0x2"), Amount: big.NewInt(456)}
			in := input{
				// The order and the authorization are words 0-7 and 9-11 of the execute arguments.
				encoded: slices.Concat(want[4:260], want[292:388]), award: big.NewInt(460), morphoExecutor: morphoExecutor,
				order: rfqexecutor.IReactorOrder{
					Request:          rfqexecutor.IReactorRequest{AmountIn: big.NewInt(123), Outputs: []rfqexecutor.IReactorOutput{output}, Deadline: big.NewInt(100)},
					SwapperSignature: []byte{0x81}, Swapper: borrower, Outputs: []rfqexecutor.IReactorOutput{output},
				},
			}
			tc.mutate(&in)
			got, err := ParseOrder(hexutil.Encode(in.encoded), in.order, in.award, in.morphoExecutor)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %v, want %s", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if data, err := got.PackFill(nil); err != nil || !bytes.Equal(data, want) {
				t.Fatalf("fill = %x, %v, want %x", data, err, want)
			}
		})
	}
}
