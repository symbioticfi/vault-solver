package rfq

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

func TestQuoteProETHMinimum(t *testing.T) {
	proETH := common.HexToAddress("0x14d032b818a24f7d64deb9287159bc063f07ec7d")
	wstETH := common.HexToAddress("0x7f39c581f595b53c5cb19bd0b3f8da6c935e2ca0")
	const minimum = "1000000000000000"
	srv := testServer()
	srv.quotes.minAmountsIn = minAmountsFor(t, proETH, minimum)
	srv.quotes.discountsEnabled = true
	srv.quotes.requireFullCoverage = true
	srv.quotes.resolveRoute = testConnectorQuoteRoute(common.HexToAddress("0x43"))

	body := validQuoteBody()
	body.TokenIn, body.TokenOut = proETH.Hex(), wstETH.Hex()
	body.Adapters[0].Asset, body.Adapters[0].AssetDecimals = wstETH.Hex(), 18
	body.Adapters[0].MaxAssets = "1000000000000000000"
	body.Adapters[0].Price = "800000000000000000"
	discountID := common.HexToHash("0x1234").Hex()
	body.Adapters[0].DiscountID, body.Adapters[0].DiscountPrecision = &discountID, "100000000"
	body.Amount = "999999999999999"
	if rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, body); rr.Code != http.StatusNoContent {
		t.Fatalf("below the minimum: got %d, want 204", rr.Code)
	}

	body.Amount = minimum
	rr := do(t, srv.handler(), http.MethodPost, "/quote", testSecret, body)
	if rr.Code != http.StatusOK {
		t.Fatalf("exact minimum: got %d, want 200 (body %s)", rr.Code, rr.Body.String())
	}
	var response quoteResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.AmountOut != "800000000000000" {
		t.Fatalf("wstETH payout = %s, want 800000000000000", response.AmountOut)
	}
}
