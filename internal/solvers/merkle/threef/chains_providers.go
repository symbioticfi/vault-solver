package threef

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/keeper"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"

	"github.com/symbioticfi/vault-solver/internal/observability"
)

// chainWin is one request the manager has won on a remote chain: 3F's live authorization for it,
// read from that chain, and the earliest mint deadline of its accepted offers.
type chainWin struct {
	Request          common.Address
	Deadline         time.Time
	Principal, Yield *big.Int
}

// wins reads the manager's accepted requests on the chain at block, soonest deadline first. The
// principal comes from the chain, never from offer rows.
func (c *chainOffers) wins(ctx context.Context, block *big.Int) ([]chainWin, error) {
	manager := c.remote.manager
	offers, err := c.workflow.bot.readOffers(ctx, manager)
	if err != nil {
		return nil, err
	}
	deadlines, err := awaitingMint(offers, manager)
	if err != nil {
		return nil, err
	}
	won := make([]chainWin, 0, len(deadlines))
	for request, deadline := range deadlines {
		principal, yield, err := c.remote.authorizedMint(ctx, request, block)
		if err != nil {
			return nil, err
		}
		if principal.Sign() == 0 {
			continue
		}
		raw, err := c.remote.client.CallContract(ctx, ethereum.CallMsg{To: &request, Data: requestABI.PackAsset()}, block)
		if err != nil {
			return nil, readFailure("funding asset read on request "+request.Hex(), err)
		}
		asset, err := requestABI.UnpackAsset(raw)
		if err != nil {
			return nil, errors.Errorf("3f invalid funding asset on request %s: %w", request.Hex(), err)
		}
		if asset == c.remote.asset {
			won = append(won, chainWin{Request: request, Deadline: deadline, Principal: principal, Yield: yield})
		}
	}
	sort.Slice(won, func(i, j int) bool {
		if !won[i].Deadline.Equal(won[j].Deadline) {
			return won[i].Deadline.Before(won[j].Deadline)
		}
		return won[i].Request.Cmp(won[j].Request) < 0
	})
	return won, nil
}

// chainNotReady records why a chain strategy has nothing to send; the keeper reads ErrNotReady as
// idle.
func chainNotReady(ctx context.Context, what, reason string) error {
	observability.Log(ctx).V(1).Info("3f "+what+" waiting", "reason", reason)
	observability.Decline(ctx, what+"_skipped", reason)
	return errors.Errorf("%w: %s", provider.ErrNotReady, reason)
}

// fundProvider drives a chain's fund recipe: it bridges what the chain's won requests still lack.
// Keeper input 0 is the amount burned. It is used from the solver's Run goroutine only.
type fundProvider struct {
	chain *chainOffers
	// ethereum is Ethereum's offer side: the bridge never takes cash its accepted mints need.
	ethereum *offerWorkflow
	// cutoff is how long before a mint deadline a bridge can still arrive in time.
	cutoff time.Duration
	now    func() time.Time
	// missed holds the requests already reported as past the cutoff.
	missed map[common.Address]bool
}

func (*fundProvider) RecipeRequirements(provider.Snapshot, recipes.Recipe, *recipes.Tree) (keeper.RecipeRequirements, error) {
	return keeper.RecipeRequirements{Inputs: []uint{0}}, nil
}

func (p *fundProvider) PrepareRecipe(ctx context.Context, snapshot provider.Snapshot, recipe recipes.Recipe, tree *recipes.Tree, _ map[uint]*big.Int) ([]provider.Output, error) {
	c := p.chain
	fund, err := readFundRecipe(recipe, tree, c.remote.manager)
	if err != nil {
		return nil, err
	}
	// The burn tracking was set up from the recipe committed at startup.
	if fund.TokenMessenger != c.remote.tokenMessenger || fund.Token != c.token || fund.Domain != c.remote.transit.destinationDomain {
		return nil, errors.Errorf("fund recipe for chain %d now burns %s through %s to domain %d, not %s through %s to domain %d as at startup; restart to follow it",
			c.remote.id, fund.Token.Hex(), fund.TokenMessenger.Hex(), fund.Domain, c.token.Hex(), c.remote.tokenMessenger.Hex(), c.remote.transit.destinationDomain)
	}
	cash, block, err := c.remote.observe(ctx)
	if err != nil {
		return nil, err
	}
	if len(cash.bridges.pending) > 0 {
		return nil, chainNotReady(ctx, "bridge", "a signed funding transaction has no confirmed outcome")
	}
	won, err := c.wins(ctx, block)
	if err != nil {
		return nil, err
	}
	if len(won) == 0 {
		return nil, chainNotReady(ctx, "bridge", "no won request with a live authorization for the funding asset")
	}
	prepared, err := recipes.DiscoverBatch(ctx, c.remote.ethereum, []common.Address{c.mintExecutor}, []common.Address{snapshot.Account}, snapshot.Caller,
		recipes.PreparationOptions{ChainID: snapshot.ChainID, Cache: c.workflow.planner.RecipeCache})
	if err != nil {
		return nil, errors.Errorf("discover mint recipe before funding chain %d: %w", c.remote.id, err)
	}
	maximum := valueCap(prepared[0].Recipe, recipes.Input, 1)
	eligible, now := won[:0], p.now()
	need := new(big.Int)
	for _, win := range won {
		if maximum != nil && win.Principal.Cmp(maximum) > 0 {
			continue
		}
		if win.Deadline.Sub(now) < p.cutoff {
			// A bridge started now cannot be delivered and minted before the deadline.
			if !p.missed[win.Request] {
				p.missed[win.Request] = true
				observability.Log(ctx).Error(errors.Errorf("mint deadline %s is less than %s away", win.Deadline.Format(time.RFC3339), p.cutoff),
					"3f mint window missed: no bridge is started for this request", "chainId", c.remote.id, "request", win.Request.Hex(), "principal", win.Principal.String())
			}
			continue
		}
		eligible = append(eligible, win)
		need.Add(need, win.Principal)
	}
	at := snapshot.BlockNumber
	raw, err := c.remote.ethereum.CallContract(ctx, ethereum.CallMsg{To: &c.token, Data: tokenABI.PackBalanceOf(snapshot.Account)}, at)
	if err != nil {
		return nil, readFailure("funding balance read", err)
	}
	idle, err := tokenABI.UnpackBalanceOf(raw)
	if err != nil {
		return nil, err
	}
	funding := recipeFunding{recipe: recipe, tree: tree, snapshot: recipes.Snapshot{BlockNumber: at.Uint64(), Executor: snapshot.Executor, Account: snapshot.Account, Caller: snapshot.Caller, Root: snapshot.Root}}
	fundable, err := funding.fundable(ctx, c.remote.ethereum, snapshot, c.token, idle)
	if err != nil {
		return nil, err
	}
	auctions, offers, err := p.ethereum.inventory(ctx, snapshot.Account)
	if err != nil {
		return nil, err
	}
	_, accepted, err := p.ethereum.bot.committed(snapshot.Account, c.token, auctions, offers, nil)
	if err != nil {
		return nil, err
	}
	allocations, amount := cash.bridges.allocate(cash, eligible, cashLedger{Ethereum: fundable, EthAccepted: accepted}.bridgeCapacity(fund.Maximum), block.Uint64())
	if amount.Sign() == 0 {
		return nil, chainNotReady(ctx, "bridge", fmt.Sprintf("chain %d needs %s for its won requests and has %s there and %s on its way; Ethereum can fund %s, of which %s is owed to accepted Ethereum mints",
			c.remote.id, need, cash.Manager, cash.Transit, fundable, accepted))
	}
	out := provider.Output{Inputs: map[uint]string{0: amount.String()}}
	if c.remote.bridgeBook != nil {
		out.Data, err = json.Marshal(allocations)
		if err != nil {
			return nil, errors.Errorf("encode 3F bridge allocations: %w", err)
		}
	}
	if idle.Cmp(amount) >= 0 {
		out.CompactBefore = fund.BurnStep
	}
	return []provider.Output{out}, nil
}

// chainMintProvider supplies one mint recipe execution per admitted request. The keeper can
// submit those portal deposits in one Ethereum transaction. Inputs are request, principal, yield.
type chainMintProvider struct {
	chain *chainOffers
	// scanWindow is how far back a deposit that has not landed yet may have been sent.
	scanWindow time.Duration
	now        func() time.Time
}

func (*chainMintProvider) RecipeRequirements(provider.Snapshot, recipes.Recipe, *recipes.Tree) (keeper.RecipeRequirements, error) {
	return keeper.RecipeRequirements{Inputs: []uint{0, 1, 2}}, nil
}

func (p *chainMintProvider) PrepareRecipe(ctx context.Context, snapshot provider.Snapshot, recipe recipes.Recipe, tree *recipes.Tree, _ map[uint]*big.Int) ([]provider.Output, error) {
	c := p.chain
	committed, err := readMintRecipe(recipe, tree, c.remote.manager, c.workflow.policy)
	if err != nil {
		return nil, err
	}
	if committed.FundingAsset != c.remote.asset {
		return nil, errors.Errorf("mint recipe for chain %d now spends %s, not %s as at startup; restart to follow it", c.remote.id, committed.FundingAsset.Hex(), c.remote.asset.Hex())
	}
	// A mint sent earlier that has not landed yet will change the balance and the authorization
	// when it does: until then the chain's state says the request is still to be minted.
	head, err := c.remote.ethereum.HeaderByNumber(ctx, nil)
	if err != nil {
		return nil, errors.Errorf("ethereum head: %w", err)
	}
	latest, from := head.Number.Uint64(), uint64(0)
	if window := uint64(p.scanWindow / ethereumBlockTime); latest > window {
		from = latest - window
	}
	deposits, err := scanDeposits(ctx, c.remote.ethereum, committed.Portal, l2Alias(snapshot.Account), c.remote.manager, from, latest)
	if err != nil {
		return nil, err
	}
	pending, err := unlanded(ctx, deposits, c.remote.client)
	if err != nil {
		return nil, err
	}
	if len(pending) > 0 {
		return nil, chainNotReady(ctx, "chain_mint", fmt.Sprintf("deposit %s to chain %d has not landed yet", pending[0].L2Hash.Hex(), c.remote.id))
	}
	cash, block, err := c.remote.observe(ctx)
	if err != nil {
		return nil, err
	}
	won, err := c.wins(ctx, block)
	if err != nil {
		return nil, err
	}
	var skips []string
	var calls [][]byte
	var outputs []provider.Output
	cashForMint := cash.bridges.mintCash(cash.Manager)
	alias := l2Alias(snapshot.Account)
	for _, win := range won {
		skip := func(format string, args ...any) {
			skips = append(skips, fmt.Sprintf("request %s: ", win.Request.Hex())+fmt.Sprintf(format, args...))
		}
		available := cashForMint.available(win.Request)
		switch {
		case !p.now().Add(30 * time.Second).Before(win.Deadline):
			skip("mint deadline %s is within 30s of now %s", win.Deadline.Format(time.RFC3339), p.now().Format(time.RFC3339))
			continue
		case committed.Maximum != nil && win.Principal.Cmp(committed.Maximum) > 0:
			skip("authorized principal %s exceeds the recipe's maximum %s", win.Principal, committed.Maximum)
			continue
		case available.Cmp(win.Principal) < 0:
			skip("the manager holds %s of the %s authorized after planned mints, with %s on its way", available, win.Principal, cash.Transit)
			continue
		}
		target, data, err := committed.l2Call(win.Request, win.Principal, win.Yield)
		if err != nil {
			return nil, err
		}
		candidate := append(calls, data)
		simulation := data
		if len(calls) != 0 {
			// Use one Base state for the prefix, so every mint sees the preceding charges.
			simulation = accessManagerBinding.PackMulticall(candidate)
		}
		if _, err := c.remote.client.CallContract(ctx, ethereum.CallMsg{From: alias, To: &target, Data: simulation}, block); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			skip("the mint fails on chain %d: %v", c.remote.id, reverts.Explain(err))
			continue
		}
		calls = candidate
		cashForMint.spend(win.Request, win.Principal)
		outputs = append(outputs, provider.Output{Inputs: map[uint]string{
			0: new(big.Int).SetBytes(win.Request.Bytes()).String(), 1: win.Principal.String(), 2: win.Yield.String(),
		}})
	}
	if len(outputs) > 0 {
		return outputs, nil
	}
	if len(won) == 0 {
		skips = append(skips, fmt.Sprintf("no won request with a live authorization for manager %s", c.remote.manager.Hex()))
	}
	return nil, chainNotReady(ctx, "chain_mint", strings.Join(skips, "; "))
}
