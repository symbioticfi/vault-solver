package threef

import (
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"

	"github.com/symbioticfi/vault-solver/api/threef"
)

func TestSharedCash(t *testing.T) {
	usdc, other := common.HexToAddress("0xa0b8"), common.HexToAddress("0xdac1")
	baseUSDC, opUSDC := common.HexToAddress("0x8335"), common.HexToAddress("0x0b2c")
	n := big.NewInt
	base := chainCash{token: usdc, asset: baseUSDC, cash: remoteCash{Manager: n(100), Transit: n(50), Committed: n(400)}, fundable: n(900)}
	op := chainCash{token: usdc, asset: opUSDC, cash: remoteCash{Manager: n(0), Transit: n(0), Committed: n(30)}, fundable: n(900)}
	reserved := map[common.Address]*big.Int{usdc: n(200)}

	ethereum, remote := sharedCash(reserved, []chainCash{base, op})
	for _, tc := range []struct {
		name  string
		hook  cashHook
		asset common.Address
		given int64
		want  int64
	}{
		// Base is owed 400 - 100 - 50 = 250 and Optimism 30: Ethereum has 1000 - 280 left to promise.
		{"ethereum, the shared token", ethereum, usdc, 1000, 720},
		{"ethereum, a token no chain shares", ethereum, other, 1000, 1000},
		// What is there or coming (150), plus Ethereum's 900 less its own 200 and Optimism's 30.
		{"base", remote[0], baseUSDC, 100, 820},
		// Nothing there, plus Ethereum's 900 less its own 200 and Base's 250.
		{"optimism", remote[1], opUSDC, 0, 450},
		{"base, another funding token of that chain", remote[0], other, 77, 77},
	} {
		got, err := tc.hook(mintMarket{Asset: tc.asset}, n(tc.given))
		if err != nil || got.Int64() != tc.want {
			t.Fatalf("%s: cash = %v err %v, want %d", tc.name, got, err, tc.want)
		}
	}

	// One chain that could not be read makes the token's cash unknown on every chain sharing it.
	ethereum, remote = sharedCash(reserved, []chainCash{base, {token: usdc, asset: opUSDC, unread: "chain 10 could not be read: rpc down"}})
	for name, hook := range map[string]func() (*big.Int, error){
		"ethereum": func() (*big.Int, error) { return ethereum(mintMarket{Asset: usdc}, n(1000)) },
		"base":     func() (*big.Int, error) { return remote[0](mintMarket{Asset: baseUSDC}, n(100)) },
	} {
		if _, err := hook(); !errors.Is(err, errCashUnknown) || !strings.Contains(err.Error(), "chain 10 could not be read") {
			t.Fatalf("%s: err = %v, want unknown cash naming the unread chain", name, err)
		}
	}
	if got, err := ethereum(mintMarket{Asset: other}, n(5)); err != nil || got.Int64() != 5 {
		t.Fatalf("a token no chain shares must not depend on the unread chain: %v %v", got, err)
	}
}

func TestOfferBotCommitted(t *testing.T) {
	bot, _, market := testBot(t)
	first, second := common.HexToAddress("0x1000000000000000000000000000000000000001"), common.HexToAddress("0x1000000000000000000000000000000000000002")
	auctions := []threef.AuctionDto{testAuction(market, 1, first), testAuction(market, 2, second)}
	open := testOffer(market, 1, "SUBMITTED", "700")
	open.RequestId = first.Hex()
	won := testOffer(market, 2, "AWAITING_MINT", "500")
	won.Id, won.RequestId, won.PendingAmount = 13, second.Hex(), "300"
	foreign := testOffer(market, 2, "SUBMITTED", "9000")
	foreign.Id, foreign.Maker, foreign.RequestId = 99, common.HexToAddress("0x999").Hex(), second.Hex()

	reserved, accepted, err := bot.committed(market.Account, market.Asset, auctions, []threef.OfferDto{open, won, foreign}, nil)
	// The open offer holds its principal; the accepted one what is still to be minted.
	if err != nil || reserved.Int64() != 1000 || accepted.Int64() != 300 {
		t.Fatalf("reserved %v accepted %v err %v, want 1000 and 300", reserved, accepted, err)
	}
	if reserved, accepted, err = bot.committed(market.Account, common.HexToAddress("0xdac1"), auctions, []threef.OfferDto{open, won}, nil); err != nil || reserved.Sign() != 0 || accepted.Sign() != 0 {
		t.Fatalf("another asset: reserved %v accepted %v err %v", reserved, accepted, err)
	}
}
