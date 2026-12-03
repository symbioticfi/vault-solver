package rfq

import (
	"encoding/json"
	"math/big"
	"net/http"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

func TestQuoteMellowMinimum(t *testing.T) {
	const wstETH = "0x7f39c581f595b53c5cb19bd0b3f8da6c935e2ca0"
	const usdc = "0xa0b86991c6218b36c1d19d4a2e9eb0ce3606eb48"
	for _, tc := range []struct {
		name, token, payout, minimum, amountOut string
		decimals                                int
	}{
		{"ProETH", "0x14d032b818a24f7d64deb9287159bc063f07ec7d", wstETH, "1000000000000000", "800000000000000", 18},
		{"earnETH", "0xbbfc8683c8fe8cf73777fede7ab9574935fea0a4", wstETH, "1000000000000000", "800000000000000", 18},
		{"earnUSD", "0x4ce1ac8f43e0e5bd7a346a98af777bf8fbea1981", usdc, "1000000000000000000", "800000", 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			token, payout := common.HexToAddress(tc.token), common.HexToAddress(tc.payout)
			srv := testServer()
			srv.quotes.minAmountsIn = minAmountsFor(t, token, tc.minimum)
			srv.quotes.discountsEnabled = true
			srv.quotes.requireFullCoverage = true
			srv.quotes.resolveRoute = testConnectorQuoteRoute(common.HexToAddress("0x43"))

			body := validQuoteBody()
			body.TokenIn, body.TokenOut = token.Hex(), payout.Hex()
			body.Adapters[0].Asset, body.Adapters[0].AssetDecimals = payout.Hex(), tc.decimals
			body.Adapters[0].MaxAssets = "1000000000000000000"
			body.Adapters[0].Price = "800000000000000000"
			discountID := common.HexToHash("0x1234").Hex()
			body.Adapters[0].DiscountID, body.Adapters[0].DiscountPrecision = &discountID, "100000000"
			amount, ok := new(big.Int).SetString(tc.minimum, 10)
			if !ok {
				t.Fatal("invalid fixture minimum")
			}
			body.Amount = new(big.Int).Sub(amount, big.NewInt(1)).String()
			if rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, body); rr.Code != http.StatusNoContent {
				t.Fatalf("below the minimum: got %d, want 204", rr.Code)
			}

			body.Amount = tc.minimum
			rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, body)
			if rr.Code != http.StatusOK {
				t.Fatalf("exact minimum: got %d, want 200 (body %s)", rr.Code, rr.Body.String())
			}
			var response quoteResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.AmountOut != tc.amountOut {
				t.Fatalf("payout = %s, want %s", response.AmountOut, tc.amountOut)
			}
		})
	}
}
