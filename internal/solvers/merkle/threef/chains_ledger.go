package threef

import "math/big"

// remoteCash is the USDC of one other chain, read at one pinned block of that chain.
type remoteCash struct {
	// Manager is the manager's balance there.
	Manager *big.Int
	// Transit was burned on Ethereum for that chain and is not yet delivered.
	Transit *big.Int
	// Committed is the reservations of that chain's offers.
	Committed *big.Int
}

// shortfall is the Ethereum cash already owed to that chain's offers.
func (r remoteCash) shortfall() *big.Int {
	owed := new(big.Int).Sub(r.Committed, r.Manager)
	return nonNegative(owed.Sub(owed, r.Transit))
}

// cashLedger is the USDC that offers on every chain draw on. Offers may only promise it once; see
// docs/THREEF-BASE-PLAN.md, "One cash ledger".
type cashLedger struct {
	// Ethereum is the account's idle balance on Ethereum, read at one pinned block.
	Ethereum *big.Int
	// EthCommitted is the reservations of Ethereum offers; EthAccepted the pending principal of the
	// accepted ones.
	EthCommitted, EthAccepted *big.Int
	Remotes                   []remoteCash
}

func nonNegative(n *big.Int) *big.Int {
	if n.Sign() < 0 {
		return new(big.Int)
	}
	return n
}

// owedExcept is the Ethereum cash owed to every other chain but skip (-1 for none).
func (l cashLedger) owedExcept(skip int) *big.Int {
	owed := new(big.Int)
	for i, remote := range l.Remotes {
		if i != skip {
			owed.Add(owed, remote.shortfall())
		}
	}
	return owed
}

// ethereumCash is the available cash of an Ethereum market before its own reservations: the idle
// balance less what the other chains are owed.
func (l cashLedger) ethereumCash() *big.Int {
	return nonNegative(new(big.Int).Sub(l.Ethereum, l.owedExcept(-1)))
}

// remoteCash is the available cash of a market on chain i before its own reservations: what is
// there or on its way, plus the Ethereum balance not reserved by Ethereum offers or owed elsewhere.
func (l cashLedger) remoteCash(i int) *big.Int {
	cash := new(big.Int).Add(l.Remotes[i].Manager, l.Remotes[i].Transit)
	cash.Add(cash, l.Ethereum)
	cash.Sub(cash, l.EthCommitted)
	return nonNegative(cash.Sub(cash, l.owedExcept(i)))
}

// bridgeAmount is what to bridge to chain i for need, the principal 3F has authorized there: the
// part not there or on its way, within the fund recipe's maximum (nil for none), never taking cash
// an accepted Ethereum mint needs. Zero means nothing can or need be sent.
func (l cashLedger) bridgeAmount(i int, need, recipeMaximum *big.Int) *big.Int {
	gap := new(big.Int).Sub(need, l.Remotes[i].Manager)
	gap.Sub(gap, l.Remotes[i].Transit)
	if spare := new(big.Int).Sub(l.Ethereum, l.EthAccepted); spare.Cmp(gap) < 0 {
		gap = spare
	}
	if recipeMaximum != nil && recipeMaximum.Cmp(gap) < 0 {
		gap = new(big.Int).Set(recipeMaximum)
	}
	return nonNegative(gap)
}
