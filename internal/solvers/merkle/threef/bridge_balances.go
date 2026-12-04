package threef

import (
	"math/big"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

type bridgeAllocation struct {
	Request   common.Address `json:"request"`
	Deadline  time.Time      `json:"deadline"`
	AuthBlock uint64         `json:"authBlock"`
	Amount    *big.Int       `json:"amount"`
}

func (a bridgeAllocation) valid() bool {
	return a.Request != (common.Address{}) && !a.Deadline.IsZero() && a.AuthBlock > 0 && a.Amount != nil && a.Amount.Sign() > 0 && a.Amount.BitLen() <= 256
}

// bridgeBalances attributes each observed burn to the requests that funded it.
// Unobserved signed burns are reconciled separately and are never spendable.
type bridgeBalances struct {
	landed, transit map[common.Address]*big.Int
	pending         map[common.Address]*big.Int
}

func (b *bridgeBalances) add(request common.Address, amount *big.Int, landed bool) {
	amounts := &b.transit
	if landed {
		amounts = &b.landed
	}
	if *amounts == nil {
		*amounts = make(map[common.Address]*big.Int)
	}
	addBridgeAmount(*amounts, request, amount)
}

func addBridgeAmount(amounts map[common.Address]*big.Int, request common.Address, amount *big.Int) {
	if amounts[request] == nil {
		amounts[request] = new(big.Int)
	}
	amounts[request].Add(amounts[request], amount)
}

func unreserved(balance *big.Int, reserved map[common.Address]*big.Int) *big.Int {
	free := new(big.Int).Set(balance)
	for _, amount := range reserved {
		free.Sub(free, amount)
	}
	return nonNegative(free)
}

// allocate first credits each request's own bridge and then any free cash. A cap
// can leave the last request partially funded; another burn can fill its remainder.
func (b bridgeBalances) allocate(cash remoteCash, wins []chainWin, limit *big.Int, authBlock uint64) ([]bridgeAllocation, *big.Int) {
	free := unreserved(cash.Manager, b.landed)
	free.Add(free, unreserved(cash.Transit, b.transit))
	capacity := new(big.Int).Set(limit)
	total := new(big.Int)
	var allocations []bridgeAllocation
	for _, win := range wins {
		need := new(big.Int).Set(win.Principal)
		if own := b.landed[win.Request]; own != nil {
			need.Sub(need, own)
		}
		if own := b.transit[win.Request]; own != nil {
			need.Sub(need, own)
		}
		need = nonNegative(need)
		used := minInt(need, free)
		free.Sub(free, used)
		need.Sub(need, used)
		amount := minInt(need, capacity)
		if amount.Sign() > 0 {
			allocations = append(allocations, bridgeAllocation{Request: win.Request, Deadline: win.Deadline, AuthBlock: authBlock, Amount: amount})
			total.Add(total, amount)
			capacity.Sub(capacity, amount)
		}
		if capacity.Sign() == 0 {
			break
		}
	}
	return allocations, total
}

type mintCash struct {
	balance, free *big.Int
	owned         map[common.Address]*big.Int
}

func (b bridgeBalances) mintCash(balance *big.Int) mintCash {
	owned := make(map[common.Address]*big.Int, len(b.landed))
	for request, amount := range b.landed {
		owned[request] = new(big.Int).Set(amount)
	}
	free := unreserved(unreserved(balance, b.landed), b.pending)
	return mintCash{balance: new(big.Int).Set(balance), free: free, owned: owned}
}

func (m mintCash) available(request common.Address) *big.Int {
	available := new(big.Int).Set(m.free)
	if own := m.owned[request]; own != nil {
		available.Add(available, own)
	}
	return minInt(available, m.balance)
}

func (m mintCash) spend(request common.Address, amount *big.Int) {
	free := new(big.Int).Set(amount)
	if own := m.owned[request]; own != nil {
		used := minInt(own, amount)
		own.Sub(own, used)
		free.Sub(free, used)
	}
	m.free.Sub(m.free, free)
	m.balance.Sub(m.balance, amount)
}

// Existing offer commitments already include their bridge allocations. Missing
// rows still hold cash until confirmed release, so add only the uncovered part.
func (b bridgeBalances) unlisted(byRequest map[common.Address]*big.Int) *big.Int {
	held := make(map[common.Address]*big.Int)
	for _, balances := range []map[common.Address]*big.Int{b.landed, b.transit, b.pending} {
		for request, amount := range balances {
			addBridgeAmount(held, request, amount)
		}
	}
	total := new(big.Int)
	for request, amount := range held {
		if counted := byRequest[request]; counted != nil {
			amount.Sub(amount, counted)
		}
		if amount.Sign() > 0 {
			total.Add(total, amount)
		}
	}
	return total
}
