package threef

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/threef"
	"github.com/symbioticfi/vault-solver/internal/observability"
	threefrates "github.com/symbioticfi/vault-solver/internal/threef"
)

// offerBook is one chain's side of an offer pass: the maker's inventory there and the markets that
// size offers on it. The books of a pass are planned together, so cash goes to the auction that
// solves first on whichever chain it is.
type offerBook struct {
	bot      *offerBot
	account  common.Address
	chainID  uint64
	markets  []offerMarket
	auctions []threef.AuctionDto
	offers   []threef.OfferDto
	// held, when set, returns the figure the markets' LiveCash reads for this chain's reservations
	// of an asset, nil when it reads none. The plan then counts the asset's reservations on it.
	held func(asset common.Address) *big.Int
	// validate re-checks, before a mutation, that what the pass read still authorizes it.
	validate func(context.Context) error

	// The rest is the plan's working state.
	byID    map[uint64]threef.AuctionDto
	live    []liveOffer
	blocked map[uint64]bool
	pending []*intent
	// Per market: the cash of its asset, the budget and the per-request principal reserved. They
	// move as the plan sizes offers. cash and budget keep what was reserved when the pass read it,
	// for the reason a review names.
	cashHeld, pair []*big.Int
	byRequest      []map[common.Address]*big.Int
	cash, budget   []*big.Int
	// failed is the first new auction that could not be read; later ones are not bid on.
	failed error
}

// offerEntry is one auction a market sizes: an unaccepted offer it manages, or a new bid.
type offerEntry struct {
	book    *offerBook
	market  int
	auction threef.AuctionDto
	id      uint64
	request common.Address
	start   time.Time
	// offer is the unaccepted offer on the auction, nil for a new bid, and previous its intent.
	offer    *liveOffer
	previous *intent
	// amount is what the plan has the auction hold: nothing until it is sized.
	amount *big.Int
	// fixed marks an offer whose re-post is unresolved: it keeps what it reserves this pass.
	fixed bool
	// reason and update are what the review asks of the open offer; yield prices a new bid.
	reason string
	update *threef.CreateOfferDto
	yield  *big.Int
}

// Operations are sent in this order: what frees cash first, then what was already promised, then
// what promises more.
const (
	opCancel = iota
	opShrink
	opRetry
	opRepost
	opCreate
	opFail
)

type offerOp struct {
	book  *offerBook
	class int
	run   func(context.Context) error
}

type offerPlan struct {
	now  time.Time
	lock time.Duration
	ops  []offerOp
}

// runOffers plans every book's offers from what the pass read and sends the changes: withdrawals
// and smaller re-posts first, so nothing is promised on cash that has not come back. Without create
// it only withdraws what the markets can no longer support and retries unresolved bids.
func runOffers(ctx context.Context, books []*offerBook, create bool) (changed bool, err error) {
	for _, k := range books {
		if k.validate != nil {
			if err := k.validate(ctx); err != nil {
				return false, err
			}
		}
	}
	plan, err := planOffers(ctx, books, create)
	if err != nil {
		return false, err
	}
	return plan.send(ctx, create)
}

// planOffers sizes the auctions of every book as if no unaccepted offer were open, one after
// another, each reserving what it gets so the next is sized on what is left. Open offers about to
// solve come first and keep what they hold; the rest follow by solve start, earliest first. Only
// the difference from what 3F lists is sent.
func planOffers(ctx context.Context, books []*offerBook, create bool) (*offerPlan, error) {
	p := &offerPlan{}
	idle := len(books) == 0
	for _, k := range books {
		if err := k.load(); err != nil {
			return nil, err
		}
		if !k.bot.Send {
			observability.Log(ctx).V(1).Info("3F offers left unchanged: send is disabled", "account", k.account.Hex())
			observability.Decline(ctx, "offer_skipped", "send is disabled")
			idle = true
		}
	}
	if idle {
		return p, nil
	}
	p.now, p.lock = books[0].bot.now(), books[0].bot.SolveLock
	for _, k := range books {
		if err := k.reserveInventory(); err != nil {
			return nil, err
		}
	}
	// One debug line per pass, not per auction: most auctions are skipped every pass.
	skips := newSkipLog(ctx)
	var entries []*offerEntry
	for _, k := range books {
		for _, previous := range k.pending {
			if market := slices.IndexFunc(k.markets, previous.matchesMarket); previous.OfferID == 0 && market >= 0 {
				p.ops = append(p.ops, k.retry(market, previous))
			}
		}
		for i := range k.live {
			offer := &k.live[i]
			previous := findIntent(k.pending, offer.id)
			market := k.manager(offer, previous)
			if offer.dto.Status != "SUBMITTED" || market < 0 || startUnreadable(ctx, k.byID[offer.auctionID]) {
				continue
			}
			entries = append(entries, &offerEntry{book: k, market: market, auction: k.byID[offer.auctionID], id: offer.auctionID, request: common.HexToAddress(offer.dto.RequestId),
				offer: offer, previous: previous, amount: offer.reservedPrincipal(previous), fixed: previous != nil && previous.Update != nil})
		}
		if create {
			entries = append(entries, k.unanswered(ctx, skips)...)
		}
	}
	for _, e := range entries {
		e.start = threefrates.SolveStart(e.auction.GetSolveStartTime())
		if !e.fixed {
			e.move(new(big.Int)) // sized from nothing, in its turn
		}
	}
	// Equal solve starts go by auction ID: an order that never changes cannot move cash back and forth.
	slices.SortStableFunc(entries, func(a, c *offerEntry) int {
		first, second := p.kept(a), p.kept(c)
		switch {
		case first != second && first:
			return -1
		case first != second:
			return 1
		case first:
			return cmp.Or(a.start.Compare(c.start), cmp.Compare(a.id, c.id))
		}
		return cmp.Or(threefrates.CompareSolve(a.start, c.start, p.now), cmp.Compare(a.id, c.id))
	})
	for _, e := range entries {
		if e.offer != nil {
			if err := p.review(e, create); err != nil {
				return nil, err
			}
		} else if e.book.failed == nil {
			e.book.failed = p.bid(e, skips)
		}
	}
	for _, e := range entries {
		p.change(e)
	}
	for _, k := range books {
		if failed := k.failed; failed != nil {
			p.ops = append(p.ops, offerOp{book: k, class: opFail, run: func(context.Context) error { return failed }})
		}
	}
	if summary := skips.flush("3F auctions skipped"); summary != "" {
		observability.Decline(ctx, "auction_skipped", summary)
	}
	return p, nil
}

// load indexes what the pass read for the book.
func (k *offerBook) load() error {
	for _, market := range k.markets {
		if err := validateMarket(market); err != nil {
			return err
		}
	}
	if len(k.auctions) > maxRows || len(k.offers) > maxRows {
		return errors.Errorf("3F offer inventory of %d auctions and %d offers exceeds the %d-row bound", len(k.auctions), len(k.offers), maxRows)
	}
	var err error
	k.failed = nil
	if k.byID, err = indexAuctions(k.auctions); err != nil {
		return err
	}
	if k.live, k.blocked, err = inventory(k.account, k.offers, k.byID); err != nil {
		return err
	}
	return nil
}

// reserveInventory counts what the book's offers and unresolved bids already reserve: each
// market's budget and per-request principal, and the cash of the asset it is funded in.
func (k *offerBook) reserveInventory() error {
	var err error
	if k.pending, err = k.bot.reconcileIntents(k.offers); err != nil {
		return err
	}
	for _, previous := range k.pending {
		id, _ := dtoID(previous.Offer.AuctionId)
		k.blocked[id] = true
	}
	count := len(k.markets)
	k.cashHeld, k.pair, k.byRequest = make([]*big.Int, count), make([]*big.Int, count), make([]map[common.Address]*big.Int, count)
	k.cash, k.budget = make([]*big.Int, count), make([]*big.Int, count)
	byAsset := make(map[common.Address]*big.Int)
	for i, market := range k.markets {
		if market.CapPerRequest {
			k.byRequest[i] = make(map[common.Address]*big.Int)
		}
		var held *big.Int
		held, k.pair[i] = reserveOffers(market, k.live, k.pending, k.byRequest[i])
		if byAsset[market.Asset] == nil {
			byAsset[market.Asset] = held
			if k.held != nil {
				if read := k.held(market.Asset); read != nil {
					byAsset[market.Asset] = read.Set(held)
				}
			}
		}
		k.cashHeld[i] = byAsset[market.Asset]
		k.cash[i], k.budget[i] = new(big.Int).Set(held), new(big.Int).Set(k.pair[i])
	}
	return nil
}

// manager is the market that manages an unaccepted offer: the one that owns its intent, or one its
// request is eligible for. -1 is none: the offer is left as listed.
func (k *offerBook) manager(offer *liveOffer, previous *intent) int {
	request := common.HexToAddress(offer.dto.RequestId)
	return slices.IndexFunc(k.markets, func(m offerMarket) bool {
		owned := previous != nil && previous.Executor == m.Executor && previous.Policy == m.Policy && previous.Asset == m.Asset && previous.UnderlyingAsset == m.UnderlyingAsset
		return owned || m.EligibleRequests[request] && offer.asset == m.Asset
	})
}

// unanswered lists the open auctions the book has no offer on, each with the market that bids on it.
func (k *offerBook) unanswered(ctx context.Context, skips *skipLog) []*offerEntry {
	var entries []*offerEntry
	for _, auction := range k.auctions {
		id, _ := dtoID(auction.Id) // indexAuctions already validated every ID.
		request := common.HexToAddress(auction.RequestId)
		if !biddable(auction) {
			skips.addf("auction %d: status %q is not open or solvable", id, auction.Status)
			continue
		}
		if k.blocked[id] {
			skips.addf("auction %d: account already has a live or pending offer on it", id)
			continue
		}
		if startUnreadable(ctx, auction) {
			skips.addf("auction %d: solve start %q is not an RFC 3339 time", id, auction.GetSolveStartTime())
			continue
		}
		asset, err := depositAsset(auction)
		if err != nil {
			k.failed = err
			break
		}
		market, funded := -1, false
		for i, m := range k.markets {
			if m.Asset != asset || m.Unserved {
				continue
			}
			if funded = true; m.EligibleRequests[request] {
				market = i
				break
			}
		}
		switch {
		case market >= 0:
			entries = append(entries, &offerEntry{book: k, market: market, auction: auction, id: id, request: request, amount: new(big.Int)})
		case funded:
			skips.addf("auction %d: request %s is not eligible for a market funded in %s", id, request.Hex(), asset.Hex())
		default:
			skips.addf("auction %d: no market is funded in its deposit asset %s", id, asset.Hex())
		}
	}
	return entries
}

// startUnreadable reports, and logs, an auction whose solve start is set but cannot be read. The
// plan ignores it: it cannot tell when the auction solves.
func startUnreadable(ctx context.Context, auction threef.AuctionDto) bool {
	text := auction.GetSolveStartTime()
	if !threefrates.SolveStartMalformed(text) {
		return false
	}
	observability.Log(ctx).Error(errors.Errorf("solve start %q is not an RFC 3339 time", text),
		"3F auction ignored: no bid, and an offer on it is left as listed", "auctionId", auction.Id)
	return true
}

// kept reports whether an entry is sized ahead of the solve order: an open offer about to solve or
// already solving, or one whose re-post is unresolved.
func (p *offerPlan) kept(e *offerEntry) bool {
	return e.fixed || e.offer != nil && threefrates.Locked(e.start, p.now, p.lock)
}

// capacity is what a market can still promise: the lesser of its budget and its cash, less what
// is reserved. Below zero, that much is promised beyond them.
func (k *offerBook) capacity(market int) *big.Int {
	budget, cash := k.left(market)
	return minInt(budget, cash)
}

// left is what a market's budget and its cash each leave after what is reserved.
func (k *offerBook) left(market int) (budget, cash *big.Int) {
	m := k.markets[market]
	return new(big.Int).Sub(m.Budget, k.pair[market]), new(big.Int).Sub(k.cashNow(market), k.cashHeld[market])
}

func (k *offerBook) cashNow(market int) *big.Int {
	if m := k.markets[market]; m.LiveCash != nil {
		return m.LiveCash()
	}
	return k.markets[market].AvailableCash
}

// limit names the tighter of a market's budget and cash, and what other offers reserve of it, own
// being the reservation of the offer asking.
func (k *offerBook) limit(market int, own *big.Int) string {
	if budget, cash := k.left(market); budget.Cmp(cash) < 0 {
		return fmt.Sprintf("policy budget %s, %s reserved by other offers", k.markets[market].Budget, new(big.Int).Sub(k.pair[market], own))
	}
	return fmt.Sprintf("cash %s, %s reserved by other offers", k.cashNow(market), new(big.Int).Sub(k.cashHeld[market], own))
}

// reserve moves what a market's offers hold on a request by delta.
func (k *offerBook) reserve(market int, request common.Address, delta *big.Int) {
	k.cashHeld[market].Add(k.cashHeld[market], delta)
	k.pair[market].Add(k.pair[market], delta)
	for i, m := range k.markets {
		if m.Asset != k.markets[market].Asset || k.byRequest[i] == nil {
			continue
		}
		if k.byRequest[i][request] == nil {
			k.byRequest[i][request] = new(big.Int)
		}
		k.byRequest[i][request].Add(k.byRequest[i][request], delta)
	}
}

// requestCap is the principal a request can still be offered within the recipe's mint cap, own
// being what the offer asking already holds of it.
func (k *offerBook) requestCap(market int, request common.Address, own *big.Int) *big.Int {
	maximum := k.markets[market].MaxPrincipal
	reserved := k.byRequest[market][request]
	if reserved == nil {
		return maximum
	}
	remaining := new(big.Int).Sub(maximum, reserved)
	if own != nil {
		remaining.Add(remaining, own)
	}
	return nonNegative(remaining)
}

// move sets what the plan has an entry's auction hold.
func (e *offerEntry) move(amount *big.Int) {
	e.book.reserve(e.market, e.request, new(big.Int).Sub(amount, e.amount))
	e.amount = amount
}

// review sizes an open offer: what its market can add to it after the auctions sized before it, or
// how much it holds too much.
func (p *offerPlan) review(e *offerEntry, create bool) error {
	k := e.book
	// The offer's own reservation is free to it.
	spare := k.capacity(e.market)
	spare.Add(spare, e.amount).Sub(spare, e.offer.reservedPrincipal(e.previous))
	if !create {
		// Nothing is added to an offer before the unanswered auctions are known.
		spare = minInt(new(big.Int), spare)
	}
	market := k.markets[e.market]
	market.MaxPrincipal = k.requestCap(e.market, e.request, e.amount)
	var err error
	if e.reason, e.update, err = k.bot.review(market, *e.offer, e.previous, e.auction, k.cash[e.market], k.budget[e.market], spare, k.limit(e.market, e.amount)); err != nil {
		return err
	}
	switch {
	case e.reason != "":
		e.move(new(big.Int))
	case e.fixed:
		// A re-post still unresolved keeps what it reserves until 3F answers.
	case e.update != nil:
		posted, _ := uintAmount(e.update.Amount)
		e.move(posted)
	default:
		e.move(new(big.Int).Set(e.offer.amount))
	}
	return nil
}

// bid sizes a new offer for an auction. The error is an auction that could not be read.
func (p *offerPlan) bid(e *offerEntry, skips *skipLog) error {
	k := e.book
	market := k.markets[e.market]
	requested, err := requestedAmount(e.auction)
	if err != nil {
		return err
	}
	maximum := k.requestCap(e.market, e.request, nil)
	free := k.capacity(e.market)
	amount := minInt(free, maximum, requested)
	if amount.Sign() <= 0 {
		skips.addf("auction %d: amount is 0 (budget %s, cash %s, %s left by the auctions sized before it, maxPrincipal %s, requested %s)",
			e.id, market.Budget, market.AvailableCash, free, maximum, requested)
		return nil
	}
	if e.yield, err = offerReturn(market, amount, e.auction); err != nil {
		return err
	}
	mismatch, err := termsMismatch(market, amount, e.yield, e.auction)
	if err != nil {
		return err
	}
	if mismatch != "" {
		skips.addf("auction %d: %s", e.id, mismatch)
		return nil
	}
	e.move(amount)
	return nil
}

// change queues what the plan asks of an entry: a withdrawal or re-post of its open offer, or a new
// bid.
func (p *offerPlan) change(e *offerEntry) {
	k, bot, market := e.book, e.book.bot, e.book.markets[e.market]
	switch {
	case e.offer != nil && e.reason != "":
		offer, reason := *e.offer, e.reason
		p.ops = append(p.ops, offerOp{book: k, class: opCancel, run: func(ctx context.Context) error {
			return bot.cancel(ctx, market, offer, reason)
		}})
	case e.offer != nil && e.update != nil:
		offer, update, class := *e.offer, e.update, opRepost
		if posted, _ := uintAmount(update.Amount); posted.Cmp(offer.amount) < 0 {
			class = opShrink
		}
		p.ops = append(p.ops, offerOp{book: k, class: class, run: func(ctx context.Context) error {
			return bot.repost(ctx, market, offer, update, bot.pending)
		}})
	case e.offer == nil && e.amount.Sign() > 0:
		// 3F stores nonces in 64 bits; positive int64 values fit signed and unsigned storage.
		nonce, err := rand.Int(rand.Reader, big.NewInt(math.MaxInt64))
		if err != nil {
			k.failed = cmp.Or(k.failed, error(errors.Errorf("create 3F offer nonce: %w", err)))
			return
		}
		nonce.Add(nonce, big.NewInt(1))
		expiration, err := bot.expiration(e.auction)
		if err != nil {
			k.failed = cmp.Or(k.failed, err)
			return
		}
		offer := threef.CreateOfferDto{AuctionId: e.auction.Id, Maker: strings.ToLower(bot.Client.Broker().Hex()), Amount: e.amount.String(), ExpectedReturn: e.yield.String(), Nonce: nonce.String(), Expiration: expiration}
		created := newIntent(market, e.request, offer)
		p.ops = append(p.ops, offerOp{book: k, class: opCreate, run: func(ctx context.Context) error {
			// Capture the exact request before HTTP can accept it and lose the response.
			bot.pending = append(bot.pending, created)
			return bot.postIntent(ctx, market, created, true)
		}})
	}
}

// retry replays a bid whose outcome 3F never confirmed, exactly as it was posted. Its amount is
// already reserved, so only other offers reduce the cash and budget left for it.
func (k *offerBook) retry(index int, previous *intent) offerOp {
	market, bot := k.markets[index], k.bot
	auctionID, _ := dtoID(previous.Offer.AuctionId)
	auction, exists := k.byID[auctionID]
	amount, _ := uintAmount(previous.Offer.Amount)
	yield, _ := uintAmount(previous.Offer.ExpectedReturn)
	available := new(big.Int).Add(k.capacity(index), amount)
	var err error
	switch {
	case !exists:
		err = errors.Errorf("3F unresolved offer on auction %d cannot be retried: auction is no longer listed", auctionID)
	case !market.EligibleRequests[previous.Request]:
		err = errors.Errorf("3F unresolved offer on auction %d cannot be retried: request %s is not eligible", auctionID, previous.Request.Hex())
	case amount.Cmp(available) > 0:
		err = errors.Errorf("3F unresolved offer on auction %d cannot be retried: amount %s exceeds available cash and budget %s", auctionID, amount, available)
	case amount.Cmp(k.requestCap(index, previous.Request, amount)) > 0:
		err = errors.Errorf("3F unresolved offer on auction %d cannot be retried: amount %s exceeds remaining mint capacity", auctionID, amount)
	default:
		var mismatch string
		if mismatch, err = termsMismatch(market, amount, yield, auction); err == nil && mismatch != "" {
			err = errors.Errorf("3F unresolved offer on auction %d cannot be retried within current rate limits: %s", auctionID, mismatch)
		}
	}
	return offerOp{book: k, class: opRetry, run: func(ctx context.Context) error {
		if err != nil {
			return err
		}
		return bot.postIntent(ctx, market, previous, false)
	}}
}

// send applies the plan. A withdrawal or smaller re-post that fails ends it: the offers after it
// count on that cash. Any other failure only stops the rest of its own book.
func (p *offerPlan) send(ctx context.Context, create bool) (changed bool, err error) {
	slices.SortStableFunc(p.ops, func(a, c offerOp) int { return cmp.Compare(a.class, c.class) })
	sent, stopped := make(map[*offerBook]bool), make(map[*offerBook]bool)
	for _, op := range p.ops {
		if stopped[op.book] || !create && op.class > opRetry {
			continue
		}
		var failure error
		if sent[op.book] && op.book.validate != nil {
			failure = op.book.validate(ctx)
		}
		if failure == nil {
			sent[op.book] = true
			failure = op.run(ctx)
		}
		switch {
		case failure == nil:
			changed = true
		case op.class <= opShrink:
			return changed, failure
		default:
			stopped[op.book] = true
			err = cmp.Or(err, failure)
		}
	}
	return changed, err
}

// cancel withdraws an unaccepted offer and confirms 3F recorded it.
func (b *offerBot) cancel(ctx context.Context, market offerMarket, offer liveOffer, reason string) error {
	observability.Log(ctx).Info("cancelling 3F offer", "account", market.Account.Hex(),
		"offerId", offer.id, "auctionId", offer.auctionID, "reason", reason)
	response, err := b.Client.Cancel(ctx, offer.id)
	if err != nil {
		return errors.Errorf("cancel 3F submitted offer: %w", err)
	}
	if response == nil || response.Status != "CANCELLED" {
		return errors.Errorf("3F cancel of offer %d did not confirm cancellation", offer.id)
	}
	if id, idErr := dtoID(response.Id); idErr != nil || id != offer.id {
		return errors.Errorf("3F cancel of offer %d returned offer %v", offer.id, response.Id)
	}
	observability.Decline(ctx, "offer_cancelled", fmt.Sprintf("offer %d on auction %d: %s", offer.id, offer.auctionID, reason))
	return nil
}
