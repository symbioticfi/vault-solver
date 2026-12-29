package morpho

import (
	"context"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/math"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/morpho/bundles"
	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/signer"
)

var (
	collateral, loanToken = common.HexToAddress("0x01"), common.HexToAddress("0x02")
	borrower              = common.HexToAddress("0x51")
	reactorAddress        = common.HexToAddress("0x30")
	executorAddress       = common.HexToAddress("0x10")
	fillData              = []byte{0xf1, 0x11}
	chainTime             = time.Unix(4_102_444_800, 0)
	market                = bundles.MarketParams{
		LoanToken: loanToken, CollateralToken: collateral, Oracle: common.HexToAddress("0x61"), Irm: common.HexToAddress("0x62"), Lltv: big.NewInt(915),
	}
)

type fakeChain struct{}

func (fakeChain) CallContract(_ context.Context, msg ethereum.CallMsg, _ *big.Int) ([]byte, error) {
	switch *msg.To {
	case morphoBlue:
		return morphoBinding.GetABI().Methods["idToMarketParams"].Outputs.Pack(market.LoanToken, market.CollateralToken, market.Oracle, market.Irm, market.Lltv)
	default:
		return nil, errors.New("unexpected call")
	}
}

func request(repay *big.Int) Request {
	return Request{
		Borrower: borrower, MarketID: common.HexToHash("0x77"), TokenIn: collateral, TokenOut: loanToken,
		AmountIn: big.NewInt(123), MinAmountOut: big.NewInt(1000), Repay: repay,
	}
}

func TestSignBindsTheFillToTheBorrowersCollateral(t *testing.T) {
	local, err := signer.NewFromHexKey(strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	seller, sender := New(fakeChain{}, local, reactorAddress), local.Address()
	termsEnd := chainTime.Add(30 * time.Second)
	for _, tc := range []struct {
		name       string
		repay      *big.Int
		validUntil time.Time
		deadline   int64
	}{{"close", nil, time.Time{}, chainTime.Add(SaleTTL).Unix()}, {"delever within the terms", big.NewInt(900), termsEnd, termsEnd.Unix()}} {
		t.Run(tc.name, func(t *testing.T) {
			sale, err := seller.Prepare(t.Context(), request(tc.repay), executorAddress, chainTime)
			if err != nil {
				t.Fatal(err)
			}
			total, deadline := big.NewInt(1100), big.NewInt(tc.deadline)
			var own executor.IReactorOrder
			var protocolSignature []byte
			call, err := sale.Sign(total, tc.validUntil, func(order executor.IReactorOrder, signature []byte) ([]byte, error) {
				own, protocolSignature = order, signature
				return fillData, nil
			})
			if err != nil {
				t.Fatal(err)
			}

			if want := (executor.IReactorOrder{
				Request: executor.IReactorRequest{
					TokenIn: collateral, AmountIn: big.NewInt(123), Deadline: deadline, Nonce: sale.Order.Request.Nonce, Protocol: sender,
				},
				SwapperSignature: own.SwapperSignature, Swapper: sender, Filler: executorAddress,
			}); fmt.Sprintf("%+v", own) != fmt.Sprintf("%+v", want) {
				t.Fatalf("own order = %+v, want %+v", own, want)
			}
			wantSigner(t, "request", reactorDigest(reactorAddress, requestHash(own.Request)), own.SwapperSignature, sender)
			wantSigner(t, "order", reactorDigest(reactorAddress, reactorOrderHash(own)), protocolSignature, sender)

			want := bundlesBinding.PackZeroExLeverageBundlesV1Close(market, big.NewInt(123), big.NewInt(1000), sale.SwapData, deadline)
			if tc.repay != nil {
				want = bundlesBinding.PackZeroExLeverageBundlesV1Delever(market, big.NewInt(123), tc.repay, sale.SwapData, math.MaxBig256, deadline)
			}
			if call.From != borrower || *call.To != BundlesAddress || string(call.Data) != string(want) ||
				sale.AmountOut.Cmp(total) != 0 || sale.Deadline.Unix() != tc.deadline {
				t.Fatalf("call = %+v, amount out %s, deadline %d", call, sale.AmountOut, sale.Deadline.Unix())
			}

			var exec struct {
				Operator, Token common.Address
				Amount          *big.Int
				Target          common.Address
				Data            []byte
			}
			unpack(t, holderBinding.GetABI(), "exec", sale.SwapData, &exec)
			if exec.Operator != executorAddress || exec.Token != collateral || exec.Amount.Int64() != 123 || exec.Target != executorAddress {
				t.Fatalf("exec = %+v", exec)
			}
			var run struct {
				Calls     []executor.IExecutorCall
				Deadline  *big.Int
				Signature []byte
			}
			unpack(t, executorBinding.GetABI(), "executeWithSignature", exec.Data, &run)
			wantCalls := []executor.IExecutorCall{
				{Target: allowanceHolder, Value: new(big.Int), Data: holderBinding.PackTransferFrom(collateral, BundlesAddress, sender, big.NewInt(123))},
				{Target: reactorAddress, Value: new(big.Int), Data: fillData},
			}
			if fmt.Sprint(run.Calls) != fmt.Sprint(wantCalls) || run.Deadline.Cmp(deadline) != 0 {
				t.Fatalf("run = %+v", run)
			}
			wantSigner(t, "calls", executeDigest(executorAddress, wantCalls, deadline), run.Signature, sender)
		})
	}
}

func TestSaleDeclines(t *testing.T) {
	local, err := signer.NewFromHexKey(strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	seller := New(fakeChain{}, local, reactorAddress)
	otherToken := request(nil)
	otherToken.TokenIn = borrower
	for _, tc := range []struct {
		name   string
		seller *Seller
		req    Request
		want   string
	}{
		{"loans off", nil, request(nil), "loanBufferBps is not configured"},
		{"another market's tokens", seller, otherToken, "but the quote sells"},
	} {
		if _, err := tc.seller.Prepare(t.Context(), tc.req, executorAddress, chainTime); !errors.Is(err, ErrDeclined) || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error = %v, want %s", tc.name, err, tc.want)
		}
	}
	sale, err := seller.Prepare(t.Context(), request(nil), executorAddress, chainTime)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sale.Sign(big.NewInt(999), time.Time{}, nil); !errors.Is(err, ErrDeclined) || !strings.Contains(err.Error(), "sale brings 999, below the quoted 1000") {
		t.Fatalf("low sale error = %v", err)
	}
}

func unpack(t *testing.T, contract abi.ABI, method string, data []byte, out any) {
	t.Helper()
	inputs := contract.Methods[method].Inputs
	values, err := inputs.Unpack(data[4:])
	if err == nil {
		err = inputs.Copy(out, values)
	}
	if err != nil {
		t.Fatalf("decode %s: %v", method, err)
	}
}

func wantSigner(t *testing.T, what string, digest common.Hash, signature []byte, want common.Address) {
	t.Helper()
	recoverable := append([]byte(nil), signature...)
	recoverable[64] -= 27
	key, err := crypto.SigToPub(digest[:], recoverable)
	if err != nil || crypto.PubkeyToAddress(*key) != want {
		t.Fatalf("%s is not signed by %s: %v", what, want.Hex(), err)
	}
}

// The digests were computed with other EIP-712 implementations: go-ethereum's own and viem.
func TestDigests(t *testing.T) {
	deadline, nonce := big.NewInt(1_900_000_000), common.BigToHash(big.NewInt(7))
	outputs := []executor.IReactorOutput{{Token: loanToken, Amount: big.NewInt(1100), Recipient: BundlesAddress}}
	order := executor.IReactorOrder{
		Request: executor.IReactorRequest{
			TokenIn: collateral, AmountIn: big.NewInt(123), Outputs: outputs, Deadline: deadline, Nonce: nonce.Big(), Protocol: borrower,
		},
		SwapperSignature: []byte{1, 2}, Swapper: borrower, Filler: executorAddress, Outputs: outputs,
	}
	for _, tc := range []struct {
		name, want string
		got        common.Hash
	}{
		{"request", "0x43919f73784caa9db30b3f8ab8ab41d32fb5f389ca83c737704072269988f53d", reactorDigest(reactorAddress, requestHash(order.Request))},
		{"order", "0x2f14502e4a4a0266967273922abcc578c4167860fb87284c9a9c039755423a86", reactorDigest(reactorAddress, reactorOrderHash(order))},
		{"calls", "0xdc2c2560a66aa7ef0f8c0fc5b0730e21716ba200f3708a008eda69e7e363ab11", executeDigest(executorAddress, []executor.IExecutorCall{{Target: reactorAddress, Value: big.NewInt(7), Data: []byte{4, 5}}}, deadline)},
	} {
		if tc.got.Hex() != tc.want {
			t.Errorf("%s digest = %s, want %s", tc.name, tc.got.Hex(), tc.want)
		}
	}
}
