package threef

import (
	"context"
	"fmt"
	"maps"
	"math/big"
	"sort"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	accountbinding "github.com/symbioticfi/merkle-executor/sdk/bindings/merkleaccount"
	"github.com/symbioticfi/merkle-executor/sdk/bindings/recipeexecutor"
	"github.com/symbioticfi/merkle-executor/sdk/keeper"
	"github.com/symbioticfi/merkle-executor/sdk/protocolio"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
	"github.com/symbioticfi/vault-solver/api/threef"
	"github.com/symbioticfi/vault-solver/internal/merklerecipe"
	"github.com/symbioticfi/vault-solver/internal/observability"
)

var tracer = observability.NewTracer("github.com/symbioticfi/vault-solver/internal/solvers/merkle/threef", Name)

type mintPlanning struct {
	*keeper.Planner

	runtime *mintProvider
	// name is the Ethereum mint strategy, the only one whose plan holds a 3F mint lease to
	// re-check. Empty checks every member.
	name string
}

func (p *mintPlanning) PrepareExecution(ctx context.Context, strategies []keeper.Strategy) (keeper.ExecutionPlan, error) {
	plan, err := p.Planner.PrepareExecution(ctx, strategies)
	if err != nil {
		return plan, err
	}
	for _, member := range plan.Members {
		if p.name != "" && member.Name != p.name {
			continue
		}
		if len(member.Plan.Outputs) != 1 || len(member.Plan.Outputs[0]) != 1 {
			providers := 0
			if len(member.Plan.Outputs) > 0 {
				providers = len(member.Plan.Outputs[0])
			}
			return keeper.ExecutionPlan{}, errors.Errorf("3f plan has %d output groups and %d providers in the first, want exactly 1 of each", len(member.Plan.Outputs), providers)
		}
		if err := p.runtime.ValidateLease(ctx, member.Plan.Snapshot, member.Plan.Outputs[0][0]); err != nil {
			return keeper.ExecutionPlan{}, err
		}
	}
	return plan, nil
}

type offerWorkflow struct {
	recipeFunding

	planner  *keeper.Planner
	strategy keeper.Strategy
	policy   common.Address
	api      interface {
		Auctions(context.Context) ([]threef.AuctionDto, error)
	}
	bot *offerBot
	// eligible checks a request against a market's policy. nil is the Ethereum check, through the
	// account's capability; a chain where the maker is not a MerkleAccount brings its own.
	eligible func(ctx context.Context, chain provider.Reader, pin provider.Snapshot, market mintMarket, request common.Address, minimum *big.Int) error
	// cash, when set, turns what the recipe can fund of a market's asset into what that market may
	// spend before its own reservations: the shared ledger's figure when several chains draw on
	// the asset. errCashUnknown leaves the market's offers untouched for the pass.
	cash func(market mintMarket, fundable *big.Int) (*big.Int, error)
	// held, when set, returns the figure cash reads for this chain's reservations of an asset, nil
	// when it reads none. A plan counts on it, so cash follows what the plan reserves.
	held func(asset common.Address) *big.Int
	// changed reports that the last evaluate mutated offers, so figures read before it are stale.
	changed bool
}

// errCashUnknown means a market's cash could not be established this pass. Its offers are neither
// created nor withdrawn on a figure that is not known.
var errCashUnknown = errors.New("3f market cash is unknown for this pass")

// recipeFunding is one committed recipe as the offer pass sizes on it.
type recipeFunding struct {
	// recipe is the committed recipe of the pass being evaluated; its funding steps size offers.
	recipe recipes.Recipe
	// snapshot and tree let the pass replay those funding steps. tree is nil when Curator could
	// not supply the account's current tree; funding is then estimated from the recipe's limits.
	snapshot recipes.Snapshot
	tree     *recipes.Tree
}

// load points the view at the recipe a pass discovered.
func (f *recipeFunding) load(ctx context.Context, planner *keeper.Planner, prepared recipes.PreparedRecipe) {
	f.recipe = prepared.Recipe
	// The replay calls the lens straight from the caller: who signs the real transaction has no
	// bearing on what the sources pay.
	f.snapshot = prepared.Snapshot
	f.snapshot.Sender = common.Address{}
	f.tree = f.permissionTree(ctx, planner, prepared.Snapshot)
}

// offerPass is what one pass read before sizing: the pinned recipe and the 3F inventory.
type offerPass struct {
	prepared recipes.PreparedRecipe
	pin      provider.Snapshot
	auctions []threef.AuctionDto
	offers   []threef.OfferDto
	markets  []mintMarket
	leaves   []common.Hash
}

func (w *offerWorkflow) Tick(ctx context.Context) (err error) {
	ctx, end := tracer.Start(ctx, "threef-merkle.offers.tick", observability.AttrAdapter.String(w.strategy.Config.Account))
	defer func() {
		// Wrapped read and SDK errors keep their RPC errors; name any revert once, here.
		err = reverts.Explain(err)
		end(err)
	}()
	pass, err := w.prepare(ctx)
	if err != nil {
		// prepare only reads, and the next tick retries it; run can post offers.
		return observability.Retryable(err)
	}
	return w.run(ctx, pass)
}

// run sizes and maintains offers on what pass read.
func (w *offerWorkflow) run(ctx context.Context, pass *offerPass) error {
	return w.evaluate(ctx, w.planner.Chain, pass.pin, pass.markets, pass.auctions, pass.offers, func(ctx context.Context) error {
		return w.validateOfferAuthorization(ctx, pass.prepared, pass.leaves)
	})
}

// prepare pins the committed recipe and reads the 3F inventory for one pass.
func (w *offerWorkflow) prepare(ctx context.Context) (*offerPass, error) {
	p := w.planner
	prepared, err := recipes.DiscoverBatch(ctx, p.Chain, []common.Address{common.HexToAddress(w.strategy.Config.Executor)}, []common.Address{common.HexToAddress(w.strategy.Config.Account)}, p.Caller, recipes.PreparationOptions{ChainID: p.ChainID, Cache: p.RecipeCache})
	if err != nil {
		return nil, err
	}
	snapshot := prepared[0].Snapshot
	pin := provider.Snapshot{ChainID: new(big.Int).Set(p.ChainID), BlockNumber: new(big.Int).SetUint64(snapshot.BlockNumber), BlockHash: snapshot.BlockHash, Timestamp: snapshot.Timestamp, Executor: snapshot.Executor, Account: snapshot.Account, Caller: snapshot.Caller, RecipeHash: snapshot.RecipeHash, Root: snapshot.Root}
	if err := verifyPolicyAccount(ctx, p.Chain, w.policy, pin.Account, pin.BlockNumber); err != nil {
		return nil, err
	}
	auctions, offers, err := w.inventory(ctx, pin.Account)
	if err != nil {
		return nil, err
	}
	markets, err := discoverMarkets(ctx, p.Chain, pin, w.policy, auctions, offers)
	if err != nil {
		return nil, err
	}
	// Every managed role participates, including the recipe's funding sources.
	leaves, err := recipeLeaves(prepared[0].Recipe)
	if err != nil {
		return nil, err
	}
	w.load(ctx, p, prepared[0])
	if w.tree != nil {
		committed, err := mintMarkets(pin, prepared[0].Recipe, w.tree, w.policy)
		if err != nil {
			return nil, err
		}
		markets = matchMintMarkets(markets, committed)
	} else if len(markets) > 0 && mayCapMintPrincipal(prepared[0].Recipe) {
		reason := fmt.Sprintf("cannot resolve principal bounds in recipe %s without permission tree for root %s", pin.RecipeHash.Hex(), pin.Root.Hex())
		observability.Log(ctx).V(1).Info("3F Ethereum offers left unchanged", "account", pin.Account.Hex(), "reason", reason)
		observability.Decline(ctx, "mint_cap_unavailable", reason)
		markets = nil
	}
	return &offerPass{prepared: prepared[0], pin: pin, auctions: auctions, offers: offers, markets: markets, leaves: leaves}, nil
}

// matchMintMarkets caps each pair at what the committed recipe can mint in one run and marks the
// pairs it cannot mint at all, so their offers are withdrawn. If more than one group can mint a
// pair, a single mint can use the largest available group cap.
func matchMintMarkets(markets, committed []mintMarket) []mintMarket {
	matched := markets[:0]
	for _, market := range markets {
		servesPair := false
		var maximum *big.Int
		for _, group := range committed {
			if group.Asset != market.Asset || (group.UnderlyingAsset != (common.Address{}) && group.UnderlyingAsset != market.UnderlyingAsset) {
				continue
			}
			servesPair = true
			if group.MaxPrincipal == nil {
				maximum = nil
				break
			}
			if maximum == nil || group.MaxPrincipal.Cmp(maximum) > 0 {
				maximum = group.MaxPrincipal
			}
		}
		market.MaxPrincipal, market.Unserved = maximum, !servesPair
		matched = append(matched, market)
	}
	return matched
}

// inventory reads the open auctions, oldest first, and the maker's offers.
func (w *offerWorkflow) inventory(ctx context.Context, maker common.Address) ([]threef.AuctionDto, []threef.OfferDto, error) {
	auctions, err := w.api.Auctions(ctx)
	if err != nil {
		return nil, nil, err
	}
	if len(auctions) > maxRows {
		return nil, nil, errors.Errorf("3f auction inventory of %d rows exceeds the %d-row bound", len(auctions), maxRows)
	}
	// Consider unanswered auctions in stable oldest-first order.
	sort.SliceStable(auctions, func(i, j int) bool { return auctions[i].Id < auctions[j].Id })
	offers, err := w.bot.readOffers(ctx, maker)
	if err != nil {
		return nil, nil, err
	}
	return auctions, offers, nil
}

// recipeLeaves lists every leaf a recipe's managed steps use.
func recipeLeaves(recipe recipes.Recipe) ([]common.Hash, error) {
	inspection, err := recipes.Inspect(recipe)
	if err != nil {
		return nil, err
	}
	var leaves []common.Hash
	for _, slot := range inspection.Slots {
		leaves = append(leaves, slot.Leaves...)
	}
	return leaves, nil
}

// permissionTree returns the account's permission tree for the snapshot's root, asking Curator once
// per root. Without it, uncapped recipes can still use the funding estimate.
func (f *recipeFunding) permissionTree(ctx context.Context, p *keeper.Planner, snapshot recipes.Snapshot) *recipes.Tree {
	if f.tree != nil && f.tree.Root == snapshot.Root {
		return f.tree
	}
	if p == nil || p.PermissionSource == nil {
		return nil
	}
	tree, err := func() (*recipes.Tree, error) {
		raw, err := p.PermissionSource.PermissionTree(ctx, p.ChainID, snapshot)
		if err != nil {
			return nil, err
		}
		tree, err := recipes.DecodeTree(raw)
		if err != nil {
			return nil, err
		}
		if tree.Root != snapshot.Root {
			return nil, errors.Errorf("permission tree root %s is not the account's root %s", tree.Root.Hex(), snapshot.Root.Hex())
		}
		return tree, nil
	}()
	if err != nil {
		reason := fmt.Sprintf("funding of account %s is estimated, not replayed: no permission tree for root %s: %v", snapshot.Account.Hex(), snapshot.Root.Hex(), err)
		observability.Log(ctx).V(1).Info("3F funding simulation unavailable", "account", snapshot.Account.Hex(), "reason", reason)
		observability.Decline(ctx, "funding_simulation_unavailable", reason)
		return nil
	}
	return tree
}

// fundable is how much of asset one run of the committed recipe can put together for the account.
// It replays the recipe's funding steps when the permission tree is at hand, so sources that share
// liquidity count once. Failing that it adds up the recipe's limits, and failing that it is the
// idle cash alone. Each step down is recorded with its reason.
func (f *recipeFunding) fundable(ctx context.Context, chain provider.Reader, pin provider.Snapshot, asset common.Address, cash *big.Int) (*big.Int, error) {
	stepDown := func(code, reason string) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		observability.Log(ctx).V(1).Info("3F funding capacity degraded", "account", pin.Account.Hex(), "reason", reason)
		observability.Decline(ctx, code, reason)
		return nil
	}
	if f.tree != nil {
		simulated, err := merklerecipe.SimulatedFunding(ctx, chain, f.snapshot, f.recipe, f.tree, asset, pin.Account)
		if err == nil {
			return simulated, nil
		}
		if !errors.Is(err, merklerecipe.ErrNoFunding) {
			if err := stepDown("funding_simulation_fallback", fmt.Sprintf("funding of %s falls back to the recipe's limits: simulation failed: %v", asset.Hex(), reverts.Explain(err))); err != nil {
				return nil, err
			}
		}
	}
	capacity, err := merklerecipe.FundingCapacity(ctx, chain, pin.Executor, pin.BlockNumber, f.recipe, asset, pin.Account, cash)
	if err == nil {
		return capacity, nil
	}
	if err := stepDown("funding_capacity_fallback", fmt.Sprintf("funding capacity of %s falls back to idle cash %s: %v", asset.Hex(), cash, err)); err != nil {
		return nil, err
	}
	return cash, nil
}

// Offers precede mint authorization, so full mint simulation cannot admit them.
// Reauthenticate the committed recipe and all roles without inventing mint data.
func (w *offerWorkflow) validateOfferAuthorization(ctx context.Context, original recipes.PreparedRecipe, leaves []common.Hash) error {
	p := w.planner
	fresh, err := recipes.DiscoverBatch(ctx, p.Chain, []common.Address{original.Snapshot.Executor}, []common.Address{original.Snapshot.Account}, p.Caller, recipes.PreparationOptions{ChainID: p.ChainID, Cache: p.RecipeCache})
	if err != nil {
		return err
	}
	a, b := original.Snapshot, fresh[0].Snapshot
	if changed := authorizationChange(a, b); changed != "" {
		return errors.Errorf("3f offer authorization changed (%s); prepare again", changed)
	}
	binding := accountbinding.NewMerkleAccount()
	requests := make([]protocolio.ReadRequest, len(leaves))
	for i, leaf := range leaves {
		requests[i] = protocolio.ContractRead(b.Account, binding.PackHasRole(leaf, b.Executor), new(big.Int).SetUint64(b.BlockNumber), true)
	}
	roles, err := protocolio.ReadGroup(ctx, p.Chain, requests...)
	if err != nil {
		return err
	}
	for i := range leaves {
		result := roles.At(i)
		if result.Err != nil {
			return errors.Errorf("3f read offer leaf role %s: %w", leaves[i].Hex(), result.Err)
		}
		allowed, err := binding.UnpackHasRole(result.Data)
		if err != nil {
			return errors.Errorf("3f decode offer leaf role: %w", err)
		}
		if !allowed {
			return errors.Errorf("3f executor %s lacks offer leaf role %s on account %s", b.Executor.Hex(), leaves[i].Hex(), b.Account.Hex())
		}
	}
	sender := p.Sender
	if sender == (common.Address{}) {
		sender = p.Caller
	}
	// Offers have no mint inputs yet. Check the execution grant without simulating
	// an invented mint; the shared planner validates the actual forwarded mint later.
	if _, err := recipes.RouteExecution(ctx, p.Chain, b, sender, recipeexecutor.NewRecipeExecutor().PackExecute(nil, nil, nil, nil)); err != nil {
		return errors.Errorf("3f offer execution authorization: %w", err)
	}
	return nil
}

// authorizationChange names how the fresh snapshot b differs from the prepared one a, "" when it does not.
func authorizationChange(a, b recipes.Snapshot) string {
	switch {
	case a.Executor != b.Executor:
		return fmt.Sprintf("executor %s became %s", a.Executor.Hex(), b.Executor.Hex())
	case a.Account != b.Account:
		return fmt.Sprintf("account %s became %s", a.Account.Hex(), b.Account.Hex())
	case a.Caller != b.Caller:
		return fmt.Sprintf("caller %s became %s", a.Caller.Hex(), b.Caller.Hex())
	case a.RecipeHash != b.RecipeHash:
		return fmt.Sprintf("recipe hash %s became %s", a.RecipeHash.Hex(), b.RecipeHash.Hex())
	case a.RecipeBlock != b.RecipeBlock:
		return fmt.Sprintf("recipe block %d became %d", a.RecipeBlock, b.RecipeBlock)
	case a.Root != b.Root:
		return fmt.Sprintf("root %s became %s", a.Root.Hex(), b.Root.Hex())
	case a.BlockNumber > b.BlockNumber:
		return fmt.Sprintf("block %d is older than prepared block %d", b.BlockNumber, a.BlockNumber)
	}
	return ""
}

// evaluate is owned by Run. Every membership result, including rejection,
// belongs to this exact pin and is discarded after the pass.
func (w *offerWorkflow) evaluate(ctx context.Context, chain provider.Reader, pin provider.Snapshot, markets []mintMarket, auctions []threef.AuctionDto, offers []threef.OfferDto, validate func(context.Context) error) error {
	w.changed = false
	book, err := w.open(ctx, chain, pin, markets, auctions, offers, validate)
	if err != nil {
		return err
	}
	w.changed, err = runBooks(ctx, book)
	return err
}

// openBook is a book whose markets are still being read: which requests each one takes.
type openBook struct {
	offerBook

	// candidates checks the request of every unanswered auction against the markets that could bid
	// on it.
	candidates func(context.Context) error
	// close reports the requests found ineligible, on the caller's span: the one the book was opened
	// under may have ended.
	close func(context.Context)
}

// runBooks sizes the offers of every book in one plan. Existing commitments are maintained first,
// on what is already known, so a failed read for an optional new bid cannot starve them. A change
// there ends the pass: the inventory read is stale.
func runBooks(ctx context.Context, books ...*openBook) (changed bool, err error) {
	plan := make([]*offerBook, len(books))
	for i, book := range books {
		plan[i] = &book.offerBook
	}
	defer func() {
		for _, book := range books {
			book.close(ctx)
		}
	}()
	if changed, err = runOffers(ctx, plan, false); err != nil || changed {
		return changed, err
	}
	for _, book := range books {
		if err := book.candidates(ctx); err != nil {
			return false, err
		}
	}
	return runOffers(ctx, plan, true)
}

// open reads the policy terms and cash of a chain's markets at pin and checks the requests the
// maker already has offers or unresolved bids on.
func (w *offerWorkflow) open(ctx context.Context, chain provider.Reader, pin provider.Snapshot, markets []mintMarket, auctions []threef.AuctionDto, offers []threef.OfferDto, validate func(context.Context) error) (*openBook, error) {
	if len(offers) > maxRows || len(auctions) > maxRows {
		return nil, errors.Errorf("3F offer inventory of %d auctions and %d offers exceeds the %d-row bound", len(auctions), len(offers), maxRows)
	}
	byID, err := indexAuctions(auctions)
	if err != nil {
		return nil, err
	}
	live, blocked, err := inventory(pin.Account, offers, byID)
	if err != nil {
		return nil, err
	}
	observations := make([]observation, len(markets))
	memberships := make([]map[common.Address]bool, len(markets))
	// skipped markets bid on nothing this pass; one whose cash is unknown is left out of the plan.
	skipped, unknown := make([]bool, len(markets)), make([]bool, len(markets))
	// cashNow asks a market's cash hook again, for the figure as a plan stands.
	cashNow := make([]func() *big.Int, len(markets))
	isEligible := w.eligible
	if isEligible == nil {
		isEligible = eligible
	}
	var pending []*intent
	if w.bot.Send {
		pending = w.bot.pending
	}
	// One debug line per pass names the ineligible requests and the policy's revert reasons.
	ineligible := newSkipLog(ctx)
	book := &openBook{bot: w.bot, account: pin.Account, chainID: pin.ChainID.Uint64(), auctions: auctions, offers: offers, held: w.held, validate: validate}
	book.close = func(ctx context.Context) {
		if summary := ineligible.flush("3F requests ineligible"); summary != "" {
			observability.Decline(ctx, "request_ineligible", fmt.Sprintf("chain %d: %s", book.chainID, summary))
		}
	}
	check := func(ctx context.Context, i int, request common.Address) error {
		if _, known := memberships[i][request]; known {
			return nil
		}
		err := isEligible(ctx, chain, pin, markets[i], request, observations[i].MinimumYield)
		if err != nil && !errors.Is(err, errIneligible) {
			return err
		}
		if err != nil {
			ineligible.addf("market %s/%s: %v", markets[i].Asset.Hex(), markets[i].UnderlyingAsset.Hex(), err)
		}
		memberships[i][request] = err == nil
		return nil
	}
	fail := func(err error) (*openBook, error) {
		book.close(ctx)
		return nil, err
	}
	for i, market := range markets {
		if market.Unserved {
			// An accepted offer on this pair could not be minted: withdraw its offers, bid nothing.
			observability.Decline(ctx, "pair_unserved", fmt.Sprintf("recipe %s does not mint %s/%s", pin.RecipeHash.Hex(), market.Asset.Hex(), market.UnderlyingAsset.Hex()))
			observations[i] = observation{Market: market, Budget: new(big.Int), MinimumYield: new(big.Int), AvailableCash: new(big.Int), MaxPrincipal: new(big.Int)}
			memberships[i] = maps.Clone(market.Requests)
			skipped[i] = true
			continue
		}
		observed, err := observePolicy(ctx, chain, pin, market)
		if err != nil {
			return fail(err)
		}
		// Offers count what the recipe can fund, not only idle cash: the mint withdraws the rest
		// from the recipe's committed sources.
		if observed.AvailableCash, err = w.fundable(ctx, chain, pin, market.Asset, observed.AvailableCash); err != nil {
			return fail(err)
		}
		if w.cash != nil {
			fundable := observed.AvailableCash
			cashNow[i] = func() *big.Int {
				cash, _ := w.cash(market, fundable) // known: the same call just answered
				return cash
			}
			if observed.AvailableCash, err = w.cash(market, fundable); errors.Is(err, errCashUnknown) {
				reason := fmt.Sprintf("market %s/%s left untouched: %v", market.Asset.Hex(), market.UnderlyingAsset.Hex(), err)
				observability.Log(ctx).V(1).Info("3F market skipped", "account", pin.Account.Hex(), "reason", reason)
				observability.Decline(ctx, "cash_unknown", reason)
				skipped[i], unknown[i] = true, true
				continue
			} else if err != nil {
				return fail(err)
			}
		}
		observations[i] = observed
		memberships[i] = make(map[common.Address]bool)
		if observed.Budget.Sign() > 0 {
			for _, previous := range pending {
				if previous.OfferID == 0 && previous.Policy == market.Policy && previous.Asset == market.Asset && previous.UnderlyingAsset == market.UnderlyingAsset {
					if err := check(ctx, i, previous.Request); err != nil {
						return fail(err)
					}
				}
			}
			for _, offer := range live {
				if offer.asset != market.Asset {
					continue
				}
				if err := check(ctx, i, common.HexToAddress(offer.dto.RequestId)); err != nil {
					return fail(err)
				}
			}
		}
	}
	for i, observed := range observations {
		if unknown[i] {
			continue
		}
		market := offerMarket{ChainID: book.chainID, Account: pin.Account, Executor: pin.Executor, Policy: observed.Market.Policy, RecipeHash: pin.RecipeHash, Asset: observed.Market.Asset, UnderlyingAsset: observed.Market.UnderlyingAsset, Budget: observed.Budget, MinimumYield1e8: observed.MinimumYield, MaxPrincipal: observed.MaxPrincipal, AvailableCash: observed.AvailableCash, EligibleRequests: memberships[i], CapPerRequest: observed.Market.MaxPrincipal != nil, Unserved: observed.Market.Unserved, LiveCash: cashNow[i]}
		book.markets = append(book.markets, market)
	}
	book.candidates = func(ctx context.Context) error {
		// Complete eligibility for every unanswered auction before creating an offer.
		bidding := make([]bool, len(markets))
		for _, auction := range auctions {
			id, _ := dtoID(auction.Id)
			if !biddable(auction) || blocked[id] {
				continue
			}
			asset, err := depositAsset(auction)
			if err != nil {
				return err
			}
			request := common.HexToAddress(auction.RequestId)
			for i, observed := range observations {
				if skipped[i] || observed.Budget.Sign() <= 0 || observed.Market.Asset != asset {
					continue
				}
				// Zero cash on a shared ledger does not rule a bid out: the plan may take it back
				// from an offer on another chain whose auction solves later.
				if observed.AvailableCash.Sign() <= 0 && cashNow[i] == nil {
					continue
				}
				if err := check(ctx, i, request); err != nil {
					return err
				}
				bidding[i] = bidding[i] || memberships[i][request]
			}
		}
		for i, observed := range observations {
			if bidding[i] || skipped[i] {
				continue
			}
			var reason string
			switch {
			case observed.Budget.Sign() <= 0:
				reason = "policy budget is 0"
			case observed.AvailableCash.Sign() <= 0:
				reason = "available cash is 0"
			default:
				reason = "no open, unblocked auction has an eligible request for this asset"
			}
			observability.Log(ctx).V(1).Info("3F market not bidding", "asset", observed.Market.Asset.Hex(),
				"underlyingAsset", observed.Market.UnderlyingAsset.Hex(), "reason", reason)
			observability.Decline(ctx, "market_skipped", fmt.Sprintf("market %s/%s: %s",
				observed.Market.Asset.Hex(), observed.Market.UnderlyingAsset.Hex(), reason))
		}
		return nil
	}
	return book, nil
}
