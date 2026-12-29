package rfq

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/bindings/oev/morpho"
	"github.com/symbioticfi/vault-solver/internal/liquidlane/execution"
	"github.com/symbioticfi/vault-solver/internal/signer"
	loans "github.com/symbioticfi/vault-solver/internal/solvers/rfq/morpho"
)

// loanChain answers the sale's two reads and fails the borrower's call with revert.
type loanChain struct {
	revert    error
	simulated ethereum.CallMsg
}

func (c *loanChain) CallContract(_ context.Context, msg ethereum.CallMsg, _ *big.Int) ([]byte, error) {
	switch {
	case msg.From != common.Address{}:
		c.simulated = msg
		return nil, c.revert
	case len(msg.Data) == 36 && string(msg.Data[:4]) == string(morpho.NewMorpho().PackIdToMarketParams([32]byte{})[:4]):
		return morpho.NewMorpho().GetABI().Methods["idToMarketParams"].Outputs.Pack(tOut, tIn, vlt, vlt, new(big.Int))
	default:
		return common.LeftPadBytes([]byte{0x53}, 32), nil
	}
}

type revertError struct{ data string }

func (revertError) Error() string    { return "execution reverted" }
func (revertError) ErrorCode() int   { return 3 }
func (e revertError) ErrorData() any { return e.data }

func TestLoanSaleHoldsLiquidityOnlyForASendableSale(t *testing.T) {
	now := time.Unix(0, 0)
	st := newStore(func() time.Time { return now })
	e := newExec(t, st, &fakeBackend{}, &fakeTxm{})
	e.discountsEnabled = false
	e.strategy, e.explicitSwaps = fixedFillStrategy{plan: baseFillPlan()}, true
	local, err := signer.NewFromHexKey(strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	rpc := &loanChain{}
	e.loans, e.simulator = loans.New(rpc, local, common.HexToAddress("0x30")), rpc
	request := loans.Request{Borrower: common.HexToAddress("0x51"), TokenIn: tIn, TokenOut: tOut, AmountIn: big.NewInt(1e18), MinAmountOut: big.NewInt(899000)}
	held := func() int { return len(st.pendingReservations("", nil)) }

	sale, err := e.sellForLoan(t.Context(), request)
	if err != nil || len(sale.SwapData) == 0 {
		t.Fatalf("sale = %+v, %v", sale, err)
	}
	if held() != 1 {
		t.Fatal("a signed sale must hold its liquidity")
	}
	if rpc.simulated.From != request.Borrower || !bytes.Contains(rpc.simulated.Data, sale.SwapData) {
		t.Fatalf("simulated call = %+v", rpc.simulated)
	}
	// The vault pays the bundles, and only the quote: the rest of the plan's 900000 is what the price can fall by.
	want, err := execution.Swap(vlt, loans.BundlesAddress, tIn, request.AmountIn, request.MinAmountOut)
	if err != nil || !bytes.Contains(sale.SwapData, want.Data) {
		t.Fatalf("the sale does not run the swap %x: %v", want.Data, err)
	}

	total := func() int64 {
		sum := new(big.Int)
		for _, amount := range st.pendingReservations("", nil) {
			sum.Add(sum, amount)
		}
		return sum.Int64()
	}
	one := total()
	if _, err := e.sellForLoan(t.Context(), request); err != nil || total() != 2*one {
		t.Fatalf("two live sales hold %d, want %d: %v", total(), 2*one, err)
	}

	rpc.revert = revertError{data: "0x08c379a0" + common.Bytes2Hex(common.LeftPadBytes([]byte{0x20}, 32)) +
		common.Bytes2Hex(common.LeftPadBytes([]byte{12}, 32)) + common.Bytes2Hex(common.RightPadBytes([]byte("unauthorized"), 32))}
	if _, err := e.sellForLoan(t.Context(), request); !errors.Is(err, loans.ErrDeclined) || !strings.Contains(err.Error(), "unauthorized") {
		t.Fatalf("reverted simulation error = %v", err)
	}
	if total() != 2*one {
		t.Fatal("a failed attempt dropped the holds of the sales signed before it")
	}
	now = now.Add(loans.SaleTTL)
	if held() != 0 {
		t.Fatal("hold outlived the sale")
	}
	if _, err := e.sellForLoan(t.Context(), request); err == nil || held() != 0 {
		t.Fatalf("a sale its borrower cannot send kept vault liquidity: %v", err)
	}
}

func TestServer_LoanSale(t *testing.T) {
	body := loanSaleRequest{
		QuoteID: validQuoteBody().QuoteID, Borrower: vlt.Hex(), MarketID: common.HexToHash("0x77").Hex(),
		TokenIn: tIn.Hex(), TokenOut: tOut.Hex(), AmountIn: "5", MinAmountOut: "4",
	}
	for _, tc := range []struct {
		name, secret string
		err          error
		status       int
	}{
		{"signed", testSecret, nil, http.StatusOK},
		{"wrong secret", "nope", nil, http.StatusForbidden},
		{"declined", testSecret, errors.Errorf("%w: no capacity", loans.ErrDeclined), http.StatusConflict},
		{"failed", testSecret, errors.New("rpc down"), http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := testServer()
			srv.sell = func(_ context.Context, request loans.Request) (*loans.Sale, error) {
				if request.AmountIn.Int64() != 5 || request.MinAmountOut.Int64() != 4 || request.Repay != nil {
					t.Fatalf("request = %+v", request)
				}
				return &loans.Sale{SwapData: []byte{1}, AmountOut: big.NewInt(6), Deadline: time.Unix(7, 0)}, tc.err
			}
			rr := do(t, srv.handler(), http.MethodPost, "/loan-sale", tc.secret, body)
			if rr.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tc.status, rr.Body)
			}
			var got map[string]any
			if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if tc.status == http.StatusOK && (got["swapData"] != "0x01" || got["amountOut"] != "6" || got["deadline"] != 7.0) {
				t.Fatalf("body = %s", rr.Body)
			}
		})
	}
}

func TestServer_LimitsLiveLoanSales(t *testing.T) {
	now, srv := time.Unix(0, 0), testServer()
	srv.quotes.now = func() time.Time { return now }
	var failure error
	srv.sell = func(context.Context, loans.Request) (*loans.Sale, error) {
		return &loans.Sale{AmountOut: big.NewInt(6), Deadline: now.Add(loans.SaleTTL)}, failure
	}
	handler := srv.handler()
	want := func(what string, quote int, borrower common.Address, status int) {
		t.Helper()
		rr := do(t, handler, http.MethodPost, "/loan-sale", testSecret, loanSaleRequest{
			QuoteID: fmt.Sprintf("00000000-0000-4000-8000-%012d", quote), Borrower: borrower.Hex(), MarketID: common.HexToHash("0x77").Hex(),
			TokenIn: tIn.Hex(), TokenOut: tOut.Hex(), AmountIn: "5", MinAmountOut: "4",
		})
		if rr.Code != status {
			t.Fatalf("%s: status = %d, want %d: %s", what, rr.Code, status, rr.Body)
		}
	}
	want("first", 1, vlt, http.StatusOK)
	want("the same quote", 1, vlt, http.StatusConflict)
	failure = errors.New("rpc down")
	want("failed", 2, vlt, http.StatusBadGateway)
	failure = nil
	want("second, after the failed one", 2, vlt, http.StatusOK)
	want("third", 3, vlt, http.StatusConflict)
	want("another borrower", 4, tIn, http.StatusOK)
	now = now.Add(loanSaleTimeout + loans.SaleTTL)
	want("after the others ended", 3, vlt, http.StatusOK)
}
