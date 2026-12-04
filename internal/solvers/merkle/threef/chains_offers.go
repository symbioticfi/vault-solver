package threef

import (
	"context"
	"fmt"
	"math/big"
	"slices"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"

	"github.com/symbioticfi/vault-solver/api/threef"
	"github.com/symbioticfi/vault-solver/internal/observability"
)

// committed is what the maker's offers hold of asset: every live offer's principal and every
// submission still unresolved, by the rule that sizes new offers; and within it the principal of
// the accepted offers waiting for their mint.
func (b *offerBot) committed(maker, asset common.Address, auctions []threef.AuctionDto, offers []threef.OfferDto, byRequest map[common.Address]*big.Int) (reserved, accepted *big.Int, err error) {
	byID, err := indexAuctions(auctions)
	if err != nil {
		return nil, nil, err
	}
	live, _, err := inventory(maker, offers, byID, b.cancelled)
	if err != nil {
		return nil, nil, err
	}
	var pending []*intent
	if b.Send {
		if pending, err = b.reconcileIntents(offers); err != nil {
			return nil, nil, err
		}
	}
	reserved, _ = reserveOffers(offerMarket{Asset: asset}, live, pending, byRequest)
	accepted = new(big.Int)
	for _, offer := range live {
		if offer.asset == asset && (offer.dto.Status == "ACCEPTED" || offer.dto.Status == "AWAITING_MINT") {
			accepted.Add(accepted, offer.amount)
		}
	}
	return reserved, accepted, nil
}

// chainOffers is the offer side of one remote chain: its 3F route and policy, driven by the same
// workflow as Ethereum against that chain's reads. Its offers and Ethereum's promise the same
// cash, so both are sized from one ledger; see docs/THREEF-BASE-PLAN.md, "One cash ledger".
type chainOffers struct {
	remote *remoteChain
	// workflow holds the chain's bot, API and policy. It has no recipe of its own.
	workflow *offerWorkflow
	// funding sizes what the fund recipe can put together on Ethereum; token is what it burns.
	funding                    recipeFunding
	token                      common.Address
	fundExecutor, mintExecutor common.Address
}

// chainRead is what one pass read for a remote chain.
type chainRead struct {
	cash     remoteCash
	pin      provider.Snapshot
	auctions []threef.AuctionDto
	offers   []threef.OfferDto
	markets  []mintMarket
	// fundable is what the fund recipe can put together of the token on Ethereum: the E of that
	// chain's cash formula.
	fundable *big.Int
	// prepared and leaves are the fund and mint recipes on Ethereum, re-checked before a mutation.
	prepared []recipes.PreparedRecipe
	leaves   [][]common.Hash
}

// read observes the chain, its 3F inventory and its two Ethereum recipes. Any failure leaves the
// shared cash unknown for the pass.
func (c *chainOffers) read(ctx context.Context) (*chainRead, error) {
	w, p := c.workflow, c.workflow.planner
	cash, block, err := c.remote.observe(ctx)
	if err != nil {
		return nil, err
	}
	pin := provider.Snapshot{ChainID: new(big.Int).SetUint64(c.remote.id), BlockNumber: block, Account: c.remote.manager, Executor: c.mintExecutor}
	if err := verifyPolicyAccount(ctx, c.remote.client, w.policy, pin.Account, block); err != nil {
		return nil, err
	}
	auctions, offers, err := w.inventory(ctx, pin.Account)
	if err != nil {
		return nil, err
	}
	markets, err := discoverMarkets(ctx, c.remote.client, pin, w.policy, auctions, offers)
	if err != nil {
		return nil, err
	}
	byRequest := make(map[common.Address]*big.Int)
	if cash.Committed, _, err = w.bot.committed(pin.Account, c.remote.asset, auctions, offers, byRequest); err != nil {
		return nil, err
	}
	cash.Unlisted = cash.bridges.unlisted(byRequest)
	cash.Committed.Add(cash.Committed, cash.Unlisted)
	executors := []common.Address{c.fundExecutor, c.mintExecutor}
	prepared, err := recipes.DiscoverBatch(ctx, p.Chain, executors, []common.Address{c.remote.account, c.remote.account}, p.Caller, recipes.PreparationOptions{ChainID: p.ChainID, Cache: p.RecipeCache})
	if err != nil {
		return nil, err
	}
	leaves := make([][]common.Hash, len(prepared))
	for i := range prepared {
		if leaves[i], err = recipeLeaves(prepared[i].Recipe); err != nil {
			return nil, err
		}
	}
	pin.RecipeHash = prepared[1].Snapshot.RecipeHash
	maximum := valueCap(prepared[1].Recipe, recipes.Input, 1)
	markets = slices.DeleteFunc(markets, func(market mintMarket) bool { return market.Asset != c.remote.asset })
	for i := range markets {
		markets[i].MaxPrincipal = maximum
	}
	c.funding.load(ctx, p, prepared[0])
	fund := prepared[0].Snapshot
	at := new(big.Int).SetUint64(fund.BlockNumber)
	raw, err := p.Chain.CallContract(ctx, ethereum.CallMsg{To: &c.token, Data: tokenABI.PackBalanceOf(fund.Account)}, at)
	if err != nil {
		return nil, readFailure("funding balance read", err)
	}
	idle, err := tokenABI.UnpackBalanceOf(raw)
	if err != nil {
		return nil, err
	}
	fundable, err := c.funding.fundable(ctx, p.Chain, provider.Snapshot{BlockNumber: at, Executor: fund.Executor, Account: fund.Account}, c.token, idle)
	if err != nil {
		return nil, err
	}
	return &chainRead{cash: cash, pin: pin, auctions: auctions, offers: offers, markets: markets, fundable: fundable, prepared: prepared, leaves: leaves}, nil
}

// cashHook is offerWorkflow.cash: what a market may spend before its own reservations.
type cashHook = func(market mintMarket, fundable *big.Int) (*big.Int, error)

// chainCash is one chain's part of a shared token's ledger for a pass.
type chainCash struct {
	// token is burned on Ethereum and arrives on the chain as asset.
	token, asset common.Address
	cash         remoteCash
	// fundable is what the chain's fund recipe can put together of token on Ethereum.
	fundable *big.Int
	// unread says why the chain could not be read this pass; the other fields are then unset.
	unread string
}

// sharedCash builds the pass's cash figures: one for Ethereum's markets and one per chain.
// reserved holds, per token that a chain shares, what Ethereum's own offers hold of it. A market in
// a token no chain shares keeps what its recipe can fund. A token one of whose chains could not be
// read is unknown everywhere: a missing balance or in-transit amount could hide cash already
// promised.
func sharedCash(reserved map[common.Address]*big.Int, chains []chainCash) (ethereum cashHook, remote []cashHook) {
	// ledger gathers the chains drawing on token; self's place among them is position.
	ledger := func(token common.Address, self int) (remotes []remoteCash, position int, unread string) {
		for i, c := range chains {
			if c.token != token {
				continue
			}
			if c.unread != "" {
				unread = c.unread
			}
			if i == self {
				position = len(remotes)
			}
			remotes = append(remotes, c.cash)
		}
		return remotes, position, unread
	}
	ethereum = func(market mintMarket, fundable *big.Int) (*big.Int, error) {
		held, isShared := reserved[market.Asset]
		if !isShared {
			return fundable, nil
		}
		remotes, _, unread := ledger(market.Asset, -1)
		if unread != "" {
			return nil, errors.Errorf("%w: %s", errCashUnknown, unread)
		}
		return cashLedger{Ethereum: fundable, EthCommitted: held, Remotes: remotes}.ethereumCash(), nil
	}
	remote = make([]cashHook, len(chains))
	for i, c := range chains {
		remote[i] = func(market mintMarket, balance *big.Int) (*big.Int, error) {
			if market.Asset != c.asset {
				// Another funding token of that chain: nothing is bridged for it.
				return balance, nil
			}
			remotes, position, unread := ledger(c.token, i)
			if unread != "" {
				return nil, errors.Errorf("%w: %s", errCashUnknown, unread)
			}
			return cashLedger{Ethereum: c.fundable, EthCommitted: reserved[c.token], Remotes: remotes}.remoteCash(position), nil
		}
	}
	return ethereum, remote
}

// tickOffers runs one offer pass over Ethereum and every configured chain. Each chain's offers are
// sized from the one ledger of the token it shares with Ethereum. A pass that changes an offer
// ends there: every figure read before the change is stale, and the next pass reads again.
func (s *Solver) tickOffers(ctx context.Context) error {
	if len(s.chains) == 0 {
		return s.offers.Tick(ctx)
	}
	pass, err := s.prepareEthereum(ctx)
	if err != nil {
		return err
	}
	reads := make([]*chainRead, len(s.chains))
	cash := make([]chainCash, len(s.chains))
	reserved := make(map[common.Address]*big.Int)
	for i, c := range s.chains {
		cash[i] = chainCash{token: c.token, asset: c.remote.asset}
		if reserved[c.token] == nil {
			if reserved[c.token], _, err = s.offers.bot.committed(pass.pin.Account, c.token, pass.auctions, pass.offers, nil); err != nil {
				return err
			}
		}
		if reads[i], err = c.read(ctx); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			err = reverts.Explain(err)
			cash[i].unread = fmt.Sprintf("chain %d could not be read: %v", c.remote.id, err)
			observability.Log(ctx).Error(err, "3f chain offer read failed; offers funded by its token are left as they are", "chainId", c.remote.id, "token", c.token.Hex())
			continue
		}
		cash[i].cash, cash[i].fundable = reads[i].cash, reads[i].fundable
	}
	var remote []cashHook
	s.offers.cash, remote = sharedCash(reserved, cash)
	if err := s.runEthereum(ctx, pass); err != nil || s.offers.changed {
		return err
	}
	for i, c := range s.chains {
		if reads[i] == nil {
			continue
		}
		c.workflow.cash = remote[i]
		if err := s.runChain(ctx, c, reads[i]); err != nil || c.workflow.changed {
			return err
		}
	}
	return nil
}

func (s *Solver) prepareEthereum(ctx context.Context) (pass *offerPass, err error) {
	ctx, end := tracer.Start(ctx, "threef-merkle.offers.prepare", observability.AttrAdapter.String(s.offers.strategy.Config.Account))
	defer func() {
		err = reverts.Explain(err)
		end(err)
	}()
	return s.offers.prepare(ctx)
}

func (s *Solver) runEthereum(ctx context.Context, pass *offerPass) (err error) {
	ctx, end := tracer.Start(ctx, "threef-merkle.offers.tick", observability.AttrAdapter.String(s.offers.strategy.Config.Account))
	defer func() {
		err = reverts.Explain(err)
		end(err)
	}()
	return s.offers.run(ctx, pass)
}

// runChain sizes and maintains one chain's offers. Before each mutation it re-checks that the
// chain's two Ethereum recipes are still the ones read, as the Ethereum pass does for its own.
func (s *Solver) runChain(ctx context.Context, c *chainOffers, read *chainRead) (err error) {
	ctx, end := tracer.Start(ctx, "threef-merkle.chain.offers.tick", observability.AttrAdapter.String(c.remote.manager.Hex()))
	defer func() {
		err = reverts.Explain(err)
		end(err)
	}()
	return c.workflow.evaluate(ctx, c.remote.client, read.pin, read.markets, read.auctions, read.offers, func(ctx context.Context) error {
		for i := range read.prepared {
			if err := c.workflow.validateOfferAuthorization(ctx, read.prepared[i], read.leaves[i]); err != nil {
				return err
			}
		}
		return nil
	})
}
