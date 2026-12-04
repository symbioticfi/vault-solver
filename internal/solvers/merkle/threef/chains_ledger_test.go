package threef

import (
	"math/big"
	"testing"
)

func TestCashLedger(t *testing.T) {
	n := big.NewInt
	for _, tc := range []struct {
		name                                               string
		eth, manager, transit, ethCommitted, baseCommitted int64
		wantShortfall, wantEthCash, wantBaseCash           int64
	}{
		{"no base offers leaves ethereum untouched", 1000, 0, 0, 300, 0, 0, 1000, 700},
		{"manager balance covers base offers", 1000, 500, 0, 300, 400, 0, 1000, 1200},
		{"transit counts like manager balance", 1000, 100, 300, 0, 400, 0, 1000, 1400},
		{"base shortfall comes out of ethereum cash", 1000, 100, 100, 300, 600, 400, 600, 900},
		{"shortfall above the balance floors at zero", 1000, 0, 0, 0, 1500, 1500, 0, 1000},
		{"ethereum reservations above everything floor base at zero", 100, 0, 0, 500, 0, 0, 100, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := cashLedger{Ethereum: n(tc.eth), EthCommitted: n(tc.ethCommitted), Remotes: []remoteCash{{Manager: n(tc.manager), Transit: n(tc.transit), Committed: n(tc.baseCommitted)}}}
			if got := l.Remotes[0].shortfall().Int64(); got != tc.wantShortfall {
				t.Fatalf("shortfall = %d, want %d", got, tc.wantShortfall)
			}
			if got := l.ethereumCash().Int64(); got != tc.wantEthCash {
				t.Fatalf("ethereum cash = %d, want %d", got, tc.wantEthCash)
			}
			if got := l.remoteCash(0).Int64(); got != tc.wantBaseCash {
				t.Fatalf("base cash = %d, want %d", got, tc.wantBaseCash)
			}
			// Offers sized from each chain's cash less its own reservations never promise more than exists.
			ethOffer := nonNegative(new(big.Int).Sub(l.ethereumCash(), l.EthCommitted))
			baseOffer := nonNegative(new(big.Int).Sub(l.remoteCash(0), l.Remotes[0].Committed))
			total := tc.eth + tc.manager + tc.transit - tc.ethCommitted - tc.baseCommitted
			for _, offer := range []*big.Int{ethOffer, baseOffer} {
				if offer.Sign() > 0 && offer.Int64() > total {
					t.Fatalf("offer %s exceeds the %d not yet promised", offer, total)
				}
			}
		})
	}
}

func TestBridgeAmount(t *testing.T) {
	n := big.NewInt
	for _, tc := range []struct {
		name                               string
		eth, manager, transit, ethAccepted int64
		need                               int64
		maximum                            *big.Int
		want                               int64
	}{
		{"bridges only the missing part", 1000, 200, 100, 0, 700, nil, 400},
		{"nothing when the manager already holds enough", 1000, 700, 0, 0, 700, nil, 0},
		{"nothing when a bridge is already on its way", 1000, 0, 700, 0, 700, nil, 0},
		{"capped by the recipe maximum", 1000, 0, 0, 0, 700, n(250), 250},
		{"never takes cash an accepted ethereum mint needs", 1000, 0, 0, 800, 700, nil, 200},
		{"nothing when accepted ethereum mints need it all", 500, 0, 0, 800, 700, nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := cashLedger{Ethereum: n(tc.eth), EthAccepted: n(tc.ethAccepted), Remotes: []remoteCash{{Manager: n(tc.manager), Transit: n(tc.transit)}}}
			_, amount := (bridgeBalances{}).allocate(l.Remotes[0], []chainWin{{Principal: n(tc.need)}}, l.bridgeCapacity(tc.maximum), 0)
			if got := amount.Int64(); got != tc.want {
				t.Fatalf("bridge amount = %d, want %d", got, tc.want)
			}
		})
	}
}

// Two other chains share the one Ethereum balance: what one is owed is not offered to the other.
func TestCashLedgerSeveralChains(t *testing.T) {
	n := big.NewInt
	l := cashLedger{Ethereum: n(1000), EthCommitted: n(100), Remotes: []remoteCash{
		{Manager: n(50), Transit: n(0), Committed: n(350)},  // owed 300
		{Manager: n(200), Transit: n(100), Committed: n(0)}, // owed nothing
	}}
	if got := l.ethereumCash().Int64(); got != 700 {
		t.Fatalf("ethereum cash = %d, want 700", got)
	}
	if got := l.remoteCash(0).Int64(); got != 950 { // 50 + 1000 - 100, nothing owed elsewhere
		t.Fatalf("first chain cash = %d, want 950", got)
	}
	if got := l.remoteCash(1).Int64(); got != 900 { // 300 + 1000 - 100 - 300 owed to the first chain
		t.Fatalf("second chain cash = %d, want 900", got)
	}
}
