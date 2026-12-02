package threef

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"math"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/threef"
	"github.com/symbioticfi/vault-solver/internal/observability"
	threefrates "github.com/symbioticfi/vault-solver/internal/threef"
)

type offerClient interface {
	mintAPI
	Broker() common.Address
	Create(ctx context.Context, offer threef.CreateOfferDto) (*threef.CreateOfferResponseDto, error)
	Cancel(ctx context.Context, id uint64) (*threef.CancelOfferResponseDto, error)
}

// offerMarket contains authenticated policy terms and cash at one closed canonical block.
// EligibleRequests comes from native policy/underlying attestation, never API metadata alone.
type offerMarket struct {
	ChainID                                              uint64
	Account, Executor, Policy, Asset, UnderlyingAsset    common.Address
	RecipeHash                                           common.Hash
	Budget, MinimumYield1e8, MaxPrincipal, AvailableCash *big.Int
	EligibleRequests                                     map[common.Address]bool
	CapPerRequest                                        bool
	// Unserved means the committed recipe cannot mint this pair: its offers are withdrawn.
	Unserved bool
}

// offerBot and its pending intents belong to the single solver Run goroutine.
// It never signs or sends a transaction. Send=false performs no API writes.
type offerBot struct {
	Client  offerClient
	pending []*intent
	// cancelled maps each offer this process cancelled to its auction. Those cancellations do not
	// block a new bid; one made elsewhere (the curator UI, or before a restart) still does.
	// shortcut: never pruned, 16 bytes per cancel; prune against the listing if cancels become frequent.
	cancelled map[uint64]uint64
	Send      bool
	// ExpiryBuffer is added to an auction's solve start to set an offer's expiration.
	ExpiryBuffer time.Duration
	Now          func() time.Time
}

type liveOffer struct {
	dto                    threef.OfferDto
	id, auctionID          uint64
	asset                  common.Address
	amount, expectedReturn *big.Int
}

func (b *offerBot) Tick(ctx context.Context, market offerMarket, auctions []threef.AuctionDto) error {
	if err := validateMarket(market); err != nil {
		return err
	}
	offers, err := b.readOffers(ctx, market.Account)
	if err != nil {
		return err
	}
	_, err = b.tickInventory(ctx, market, auctions, offers, true)
	return err
}

// readOffers authenticates one inventory shared by maintenance and bidding.
func (b *offerBot) readOffers(ctx context.Context, account common.Address) ([]threef.OfferDto, error) {
	if b.Client == nil {
		return nil, errors.New("3F offer client is required")
	}
	if b.Client.Broker() == (common.Address{}) {
		return nil, errors.New("3F offer broker is required")
	}
	if err := b.Client.Identity(ctx, account); err != nil {
		return nil, errors.Errorf("verify 3F default maker: %w", err)
	}
	offers, err := b.Client.Offers(ctx)
	if err != nil {
		return nil, errors.Errorf("list 3F offers: %w", err)
	}
	return offers, nil
}

// tickInventory returns true after an API mutation so the caller discards its
// shared inventory. Maintenance-only passes withdraw, retry and re-post existing offers but
// never bid on a new auction.
func (b *offerBot) tickInventory(ctx context.Context, market offerMarket, auctions []threef.AuctionDto, offers []threef.OfferDto, create bool) (bool, error) {
	if err := validateMarket(market); err != nil {
		return false, err
	}
	if len(auctions) > maxRows || len(offers) > maxRows {
		return false, errors.Errorf("3F offer inventory of %d auctions and %d offers exceeds the %d-row bound", len(auctions), len(offers), maxRows)
	}
	byID, err := indexAuctions(auctions)
	if err != nil {
		return false, err
	}
	live, blocked, err := inventory(market.Account, offers, byID, b.cancelled)
	if err != nil {
		return false, err
	}
	if !b.Send {
		observability.Log(ctx).V(1).Info("3F offers left unchanged: send is disabled", "account", market.Account.Hex())
		observability.Decline(ctx, "offer_skipped", "send is disabled")
		return false, nil
	}
	pending, err := b.reconcileIntents(offers)
	if err != nil {
		return false, err
	}
	for _, previous := range pending {
		id, _ := dtoID(previous.Offer.AuctionId)
		blocked[id] = true
	}
	var byRequest map[common.Address]*big.Int
	if market.CapPerRequest {
		byRequest = make(map[common.Address]*big.Int)
	}
	reserved, pairReserved := reserveOffers(market, live, pending, byRequest)
	requestCap := func(request common.Address, own *big.Int) *big.Int {
		requestReserved := byRequest[request]
		if requestReserved == nil {
			return market.MaxPrincipal
		}
		remaining := new(big.Int).Sub(market.MaxPrincipal, requestReserved)
		if own != nil {
			remaining.Add(remaining, own)
		}
		return nonNegative(remaining)
	}
	capacity := minInt(new(big.Int).Sub(market.Budget, pairReserved), new(big.Int).Sub(market.AvailableCash, reserved))
	// Every unaccepted offer is reviewed once: withdrawn if the market can no longer support it,
	// re-posted if better terms fit. Withdrawals go first; one re-post waits behind the retries.
	var improved *liveOffer
	var improvement *threef.CreateOfferDto
	for index := range live {
		offer := &live[index]
		if offer.dto.Status != "SUBMITTED" {
			continue
		}
		previous := findIntent(pending, offer.id)
		marketForOffer := market
		marketForOffer.MaxPrincipal = requestCap(common.HexToAddress(offer.dto.RequestId), offer.reservedPrincipal(previous))
		reason, update, reviewErr := b.review(marketForOffer, *offer, previous, byID[offer.auctionID], reserved, pairReserved, capacity)
		if reviewErr != nil {
			return false, reviewErr
		}
		if update != nil && improved == nil {
			improved, improvement = offer, update
		}
		if reason == "" {
			continue
		}
		observability.Log(ctx).Info("cancelling 3F offer", "account", market.Account.Hex(),
			"offerId", offer.id, "auctionId", offer.auctionID, "reason", reason)
		response, cancelErr := b.Client.Cancel(ctx, offer.id)
		if cancelErr != nil {
			return false, errors.Errorf("cancel 3F submitted offer: %w", cancelErr)
		}
		if response == nil || response.Status != "CANCELLED" {
			return false, errors.Errorf("3F cancel of offer %d did not confirm cancellation", offer.id)
		}
		if id, idErr := dtoID(response.Id); idErr != nil || id != offer.id {
			return false, errors.Errorf("3F cancel of offer %d returned offer %v", offer.id, response.Id)
		}
		observability.Decline(ctx, "offer_cancelled", fmt.Sprintf("offer %d on auction %d: %s", offer.id, offer.auctionID, reason))
		if b.cancelled == nil {
			b.cancelled = make(map[uint64]uint64)
		}
		b.cancelled[offer.id] = offer.auctionID
		return true, nil
	}
	for _, previous := range pending {
		if previous.OfferID != 0 || !previous.matchesMarket(market) {
			continue
		}
		auctionID, _ := dtoID(previous.Offer.AuctionId)
		auction, exists := byID[auctionID]
		amount, _ := uintAmount(previous.Offer.Amount)
		yield, _ := uintAmount(previous.Offer.ExpectedReturn)
		// The original amount is already reserved; only other offers reduce
		// the cash and pair budget available to replay this exact request.
		available := new(big.Int).Add(capacity, amount)
		switch {
		case !exists:
			return false, errors.Errorf("3F unresolved offer on auction %d cannot be retried: auction is no longer listed", auctionID)
		case !market.EligibleRequests[previous.Request]:
			return false, errors.Errorf("3F unresolved offer on auction %d cannot be retried: request %s is not eligible", auctionID, previous.Request.Hex())
		case amount.Cmp(available) > 0:
			return false, errors.Errorf("3F unresolved offer on auction %d cannot be retried: amount %s exceeds available cash and budget %s", auctionID, amount, available)
		case amount.Cmp(requestCap(previous.Request, amount)) > 0:
			return false, errors.Errorf("3F unresolved offer on auction %d cannot be retried: amount %s exceeds remaining mint capacity", auctionID, amount)
		}
		mismatch, err := termsMismatch(market, amount, yield, auction)
		if err != nil {
			return false, err
		}
		if mismatch != "" {
			return false, errors.Errorf("3F unresolved offer on auction %d cannot be retried within current rate limits: %s", auctionID, mismatch)
		}
		return true, b.postIntent(ctx, market, previous, false)
	}
	if improved != nil {
		return true, b.repost(ctx, market, *improved, improvement, pending)
	}
	if !create {
		return false, nil
	}
	remaining := capacity
	if remaining.Sign() <= 0 {
		observability.Log(ctx).V(1).Info("3F offer not created: no capacity", "account", market.Account.Hex(),
			"budget", market.Budget.String(), "budgetReserved", pairReserved.String(),
			"availableCash", market.AvailableCash.String(), "cashReserved", reserved.String())
		observability.Decline(ctx, "offer_skipped", fmt.Sprintf("no capacity: budget %s (reserved %s), cash %s (reserved %s)",
			market.Budget, pairReserved, market.AvailableCash, reserved))
		return false, nil
	}
	// One debug line per pass, not per auction: most auctions are skipped every pass.
	skips := newSkipLog(ctx)
	defer func() {
		if summary := skips.flush("3F auctions skipped", "account", market.Account.Hex()); summary != "" {
			observability.Decline(ctx, "auction_skipped", summary)
		}
	}()
	for _, auction := range auctions {
		id, _ := dtoID(auction.Id) // indexAuctions already validated every ID.
		skip := func(format string, args ...any) {
			skips.addf("auction %d: "+format, append([]any{id}, args...)...)
		}
		if !biddable(auction) {
			skip("status %q is not open or solvable", auction.Status)
			continue
		}
		request, addressErr := address(auction.RequestId)
		if addressErr != nil {
			return false, addressErr
		}
		if blocked[id] {
			skip("account already has a live, cancelled or pending offer on it")
			continue
		}
		if !market.EligibleRequests[request] {
			skip("request %s is not eligible for this market", request.Hex())
			continue
		}
		asset, assetErr := depositAsset(auction)
		if assetErr != nil {
			return false, assetErr
		}
		if asset != market.Asset {
			skip("deposit asset %s does not match market asset %s", asset.Hex(), market.Asset.Hex())
			continue
		}
		requested, amountErr := requestedAmount(auction)
		if amountErr != nil {
			return false, amountErr
		}
		maximum := requestCap(request, nil)
		amount := minInt(remaining, maximum, requested)
		if amount.Sign() <= 0 {
			skip("amount is 0 (capacity %s, maxPrincipal %s, requested %s)", remaining, maximum, requested)
			continue
		}
		yield, rateErr := offerReturn(market, amount, auction)
		if rateErr != nil {
			return false, rateErr
		}
		mismatch, fitErr := termsMismatch(market, amount, yield, auction)
		if fitErr != nil {
			return false, fitErr
		}
		if mismatch != "" {
			skip("%s", mismatch)
			continue
		}
		// 3F stores nonces in 64 bits; positive int64 values fit signed and unsigned storage.
		nonce, randomErr := rand.Int(rand.Reader, big.NewInt(math.MaxInt64))
		if randomErr != nil {
			return false, errors.Errorf("create 3F offer nonce: %w", randomErr)
		}
		nonce.Add(nonce, big.NewInt(1))
		expiration, clockErr := b.expiration(auction)
		if clockErr != nil {
			return false, clockErr
		}
		offer := threef.CreateOfferDto{AuctionId: auction.Id, Maker: strings.ToLower(b.Client.Broker().Hex()), Amount: amount.String(), ExpectedReturn: yield.String(), Nonce: nonce.String(), Expiration: expiration}
		created := newIntent(market, request, offer)
		// Capture the exact request before HTTP can accept it and lose the response.
		b.pending = append(pending, created)
		return true, b.postIntent(ctx, market, created, true)
	}
	return false, nil
}

// expiration anchors an offer to the auction's solve start plus the configured buffer, like the
// non-Merkle 3F solver, so it stays live through the solve window and the mint lease after it.
func (b *offerBot) expiration(auction threef.AuctionDto) (string, error) {
	now := time.Now()
	if b.Now != nil {
		now = b.Now()
	}
	expires := threefrates.OfferExpiration(auction.GetSolveStartTime(), b.ExpiryBuffer, now)
	if now.Unix() <= 0 || !expires.After(now) {
		return "", errors.Errorf("3F offer expiration %d is not after clock %d (offerExpiryBuffer %s)", expires.Unix(), now.Unix(), b.ExpiryBuffer)
	}
	return strconv.FormatInt(expires.Unix(), 10), nil
}

// review is the one place an unaccepted offer is judged each pass. It returns a reason to withdraw
// the offer when the market can no longer support it, new terms when better ones fit, or neither to
// leave it as listed. An offer is managed here when this market owns its intent or its request is
// eligible for this market. Better terms are a larger principal that now fits or a return at the
// current price, as in the non-Merkle 3F solver. An offer is never shrunk: one that no longer fits
// whole is withdrawn and its auction is bid on again at the size that does.
func (b *offerBot) review(m offerMarket, offer liveOffer, previous *intent, auction threef.AuctionDto, cash, pair, capacity *big.Int) (withdraw string, update *threef.CreateOfferDto, err error) {
	request := common.HexToAddress(offer.dto.RequestId)
	owned := previous != nil && previous.Executor == m.Executor && previous.Policy == m.Policy && previous.Asset == m.Asset && previous.UnderlyingAsset == m.UnderlyingAsset
	eligibleRequest := m.EligibleRequests[request]
	switch {
	case !owned && !eligibleRequest:
		return "", nil, nil
	case owned && !previous.matchesMarket(m):
		return fmt.Sprintf("intent recipe hash %s no longer matches market recipe hash %s", previous.RecipeHash.Hex(), m.RecipeHash.Hex()), nil, nil
	case owned && !eligibleRequest:
		return fmt.Sprintf("request %s is no longer eligible for this market", request.Hex()), nil, nil
	case offer.asset != m.Asset:
		return "", nil, nil
	case m.Unserved:
		return fmt.Sprintf("the committed recipe %s does not mint %s/%s", m.RecipeHash.Hex(), m.Asset.Hex(), m.UnderlyingAsset.Hex()), nil, nil
	case cash.Cmp(m.AvailableCash) > 0:
		return fmt.Sprintf("reserved cash %s exceeds available cash %s", cash, m.AvailableCash), nil, nil
	case pair.Cmp(m.Budget) > 0:
		return fmt.Sprintf("reserved budget %s exceeds policy budget %s", pair, m.Budget), nil, nil
	}
	stale, err := termsMismatch(m, offer.amount, offer.expectedReturn, auction)
	if err != nil {
		return "", nil, err
	}
	if stale != "" {
		// Withdrawn below unless a re-post can carry terms that fit.
		withdraw = "terms no longer fit: " + stale
	}
	// A re-post needs an open auction and an intent this market may rewrite.
	if !biddable(auction) || previous != nil && (previous.updateRejected || !previous.matchesMarket(m)) {
		return withdraw, nil, nil
	}
	if previous != nil && previous.Update != nil {
		amount, _ := uintAmount(previous.Update.Amount)
		if amount.Cmp(m.MaxPrincipal) > 0 {
			return "pending update exceeds remaining mint capacity", nil, nil
		}
		return "", previous.Update, nil // outcome unknown: retry the same re-post
	}
	requested, err := requestedAmount(auction)
	if err != nil {
		return "", nil, err
	}
	// The offer's own principal is already reserved, so it counts as available to itself.
	grown := minInt(new(big.Int).Add(capacity, offer.amount), m.MaxPrincipal, requested)
	for _, principal := range []*big.Int{grown, offer.amount} {
		if principal.Cmp(offer.amount) < 0 {
			continue
		}
		target, err := offerReturn(m, principal, auction)
		if err != nil {
			return "", nil, err
		}
		expiration, err := b.expiration(auction)
		if err != nil {
			return "", nil, err
		}
		candidate := threef.CreateOfferDto{AuctionId: offer.dto.AuctionId, Maker: strings.ToLower(b.Client.Broker().Hex()), Amount: principal.String(), ExpectedReturn: target.String(), Nonce: offer.dto.Nonce, Expiration: expiration}
		problem, err := termsMismatch(m, principal, target, auction)
		if err != nil {
			return "", nil, err
		}
		if problem != "" || unsignedOfferProblem(candidate, b.Client.Broker()) != "" {
			continue
		}
		if stale == "" && principal.Cmp(offer.amount) == 0 && offer.expectedReturn.Cmp(target) <= 0 {
			return "", nil, nil // already at the best terms
		}
		return "", &candidate, nil
	}
	return withdraw, nil, nil
}

// repost sends update for offer under the offer's own nonce: 3F keys an update on the auction, maker
// and nonce.
func (b *offerBot) repost(ctx context.Context, market offerMarket, offer liveOffer, update *threef.CreateOfferDto, pending []*intent) error {
	previous := findIntent(pending, offer.id)
	if previous != nil && previous.Update != nil {
		return b.postUpdate(ctx, market, previous, false)
	}
	if previous == nil {
		// An offer made in the curator UI or before a restart: adopt the terms the API lists.
		previous = newIntent(market, common.HexToAddress(offer.dto.RequestId), threef.CreateOfferDto{AuctionId: offer.dto.AuctionId, Maker: update.Maker, Amount: offer.dto.Amount, ExpectedReturn: offer.dto.ExpectedReturn, Nonce: offer.dto.Nonce, Expiration: offer.dto.Expiration})
		previous.OfferID = offer.id
		b.pending = append(pending, previous)
	}
	// Capture the re-post before HTTP can accept it and lose the response.
	previous.Update = update
	observability.Log(ctx).Info("re-posting 3F offer", "account", market.Account.Hex(), "offerId", offer.id, "auctionId", offer.auctionID,
		"principal", offer.amount.String(), "newPrincipal", update.Amount, "expectedReturn", offer.expectedReturn.String(), "newExpectedReturn", update.ExpectedReturn)
	return b.postUpdate(ctx, market, previous, true)
}

// postUpdate sends the retained re-post. A confirmed update replaces the intent's terms. A refusal
// leaves the offer at its listed terms and stops further re-posts of it; an unknown outcome keeps the
// re-post, so the larger principal stays reserved and the next pass retries it.
func (b *offerBot) postUpdate(ctx context.Context, market offerMarket, pending *intent, first bool) error {
	response, err := b.Client.Create(ctx, *pending.Update)
	if err != nil {
		var failure *apiStatusError
		if !definiteRejection(err) && (!errors.As(err, &failure) || failure.status != http.StatusConflict) {
			return errors.Errorf("3F offer %d update outcome unresolved; retained re-post for auction %v nonce %s: %w", pending.OfferID, pending.Offer.AuctionId, pending.Offer.Nonce, err)
		}
		pending.updateRejected = true
		// A rejected retry cannot disprove acceptance of the earlier request.
		if first {
			pending.Update = nil
		}
		return errors.Errorf("3F offer %d update rejected; it stays at its listed terms: %w", pending.OfferID, err)
	}
	if response == nil {
		return errors.Errorf("3F offer %d update outcome unresolved for auction %v nonce %s: empty response", pending.OfferID, pending.Offer.AuctionId, pending.Offer.Nonce)
	}
	if id, idErr := dtoID(response.Id); idErr != nil || id != pending.OfferID {
		pending.updateRejected = true
		return errors.Errorf("3F update of offer %d on auction %v returned offer %v instead of updating it", pending.OfferID, pending.Offer.AuctionId, response.Id)
	}
	pending.Offer, pending.Update = *pending.Update, nil
	observability.Log(ctx).Info("3F PUSH offer updated", "account", market.Account.Hex(), "auctionId", pending.Offer.AuctionId, "offerId", pending.OfferID)
	return nil
}

func (b *offerBot) postIntent(ctx context.Context, market offerMarket, pending *intent, first bool) error {
	response, err := b.Client.Create(ctx, pending.Offer)
	if err != nil {
		// A rejected retry cannot disprove acceptance of the earlier request.
		if first && definiteRejection(err) {
			b.pending = withoutIntent(b.pending, pending)
			// 3F refused a new offer on this auction: an earlier cancel of ours blocks it again.
			auctionID, _ := dtoID(pending.Offer.AuctionId)
			maps.DeleteFunc(b.cancelled, func(_, auction uint64) bool { return auction == auctionID })
			return errors.Errorf("3F offer rejected: %w", err)
		}
		return errors.Errorf("3F offer POST outcome unresolved; retained intent for auction %v nonce %s: %w", pending.Offer.AuctionId, pending.Offer.Nonce, err)
	}
	if response == nil {
		return errors.Errorf("3F offer POST outcome unresolved for auction %v nonce %s: empty response", pending.Offer.AuctionId, pending.Offer.Nonce)
	}
	pending.OfferID, err = dtoID(response.Id)
	if err != nil {
		return err
	}
	observability.Log(ctx).Info("3F PUSH offer submitted", "account", market.Account.Hex(), "auctionId", pending.Offer.AuctionId, "offerId", pending.OfferID)
	return nil
}

// A re-post still in flight may already hold the larger principal.
func (o liveOffer) reservedPrincipal(previous *intent) *big.Int {
	if previous != nil && previous.Update != nil && o.dto.Status == "SUBMITTED" {
		if update, _ := uintAmount(previous.Update.Amount); update.Cmp(o.amount) > 0 {
			return update
		}
	}
	return o.amount
}

// Cash is shared by funding asset; policy budget is shared by funding/underlying
// pair. API rows and their RAM intents represent one reservation, not two.
func reserveOffers(m offerMarket, live []liveOffer, pending []*intent, byRequest map[common.Address]*big.Int) (cash, pair *big.Int) {
	cash, pair = new(big.Int), new(big.Int)
	addRequest := func(request common.Address, amount *big.Int) {
		if byRequest == nil {
			return
		}
		if byRequest[request] == nil {
			byRequest[request] = new(big.Int)
		}
		byRequest[request].Add(byRequest[request], amount)
	}
	listed := make(map[uint64]bool, len(live))
	for _, offer := range live {
		listed[offer.id] = true
		if offer.asset == m.Asset {
			previous := findIntent(pending, offer.id)
			amount := offer.reservedPrincipal(previous)
			request := common.HexToAddress(offer.dto.RequestId)
			cash.Add(cash, amount)
			addRequest(request, amount)
			ownedPair := previous != nil && previous.Policy == m.Policy && previous.UnderlyingAsset == m.UnderlyingAsset
			if ownedPair || m.EligibleRequests[request] {
				pair.Add(pair, amount)
			}
		}
	}
	for _, previous := range pending {
		if listed[previous.OfferID] || previous.Asset != m.Asset {
			continue
		}
		amount, _ := uintAmount(previous.Offer.Amount)
		cash.Add(cash, amount)
		addRequest(previous.Request, amount)
		if previous.Policy == m.Policy && previous.UnderlyingAsset == m.UnderlyingAsset {
			pair.Add(pair, amount)
		}
	}
	return cash, pair
}

func validateMarket(m offerMarket) error {
	var missing string
	switch {
	case m.ChainID == 0:
		missing = "chain ID"
	case m.Account == (common.Address{}):
		missing = "account"
	case m.Executor == (common.Address{}):
		missing = "executor"
	case m.Policy == (common.Address{}):
		missing = "policy"
	case m.Asset == (common.Address{}):
		missing = "asset"
	case m.UnderlyingAsset == (common.Address{}):
		missing = "underlying asset"
	case m.RecipeHash == (common.Hash{}):
		missing = "recipe hash"
	}
	if missing != "" {
		return errors.Errorf("3F market %s is zero", missing)
	}
	for _, field := range []struct {
		name   string
		amount *big.Int
	}{{"budget", m.Budget}, {"minimum yield", m.MinimumYield1e8}, {"maxPrincipal", m.MaxPrincipal}, {"available cash", m.AvailableCash}} {
		if field.amount == nil || field.amount.Sign() < 0 || field.amount.BitLen() > 256 {
			return errors.Errorf("3F market %s %v is not a uint256", field.name, field.amount)
		}
	}
	return nil
}

func indexAuctions(auctions []threef.AuctionDto) (map[uint64]threef.AuctionDto, error) {
	indexed := make(map[uint64]threef.AuctionDto, len(auctions))
	for _, auction := range auctions {
		id, err := dtoID(auction.Id)
		if err != nil {
			return nil, err
		}
		if _, exists := indexed[id]; exists {
			return nil, errors.Errorf("duplicate 3F auction ID %d", id)
		}
		if _, err := address(auction.RequestId); err != nil {
			return nil, errors.Errorf("3F auction %d requestId: %w", id, err)
		}
		indexed[id] = auction
	}
	return indexed, nil
}

// inventory lists the maker's live offers and the auctions it must not bid on again. A cancelled
// offer blocks its auction unless this process cancelled it (selfCancelled).
func inventory(maker common.Address, offers []threef.OfferDto, auctions map[uint64]threef.AuctionDto, selfCancelled map[uint64]uint64) ([]liveOffer, map[uint64]bool, error) {
	live := make([]liveOffer, 0, len(offers))
	blocked := make(map[uint64]bool)
	seen := make(map[uint64]bool)
	for _, offer := range offers {
		owner, err := address(offer.Maker)
		if err != nil {
			return nil, nil, errors.Errorf("3F offer %v maker: %w", offer.Id, err)
		}
		if owner != maker {
			continue
		}
		id, err := dtoID(offer.Id)
		if err != nil {
			return nil, nil, err
		}
		auctionID, err := dtoID(offer.AuctionId)
		if err != nil {
			return nil, nil, err
		}
		if seen[id] {
			return nil, nil, errors.Errorf("duplicate 3F offer ID %d", id)
		}
		seen[id] = true
		isLive, err := liveStatus(offer.Status)
		if err != nil {
			return nil, nil, errors.Errorf("3F offer %d: %w", id, err)
		}
		if _, own := selfCancelled[id]; !own && (offer.Status == "CANCELLED" || offer.Status == "CANCELED") {
			blocked[auctionID] = true
		}
		for _, field := range []struct{ name, value string }{
			{"amount", offer.Amount}, {"expectedReturn", offer.ExpectedReturn}, {"nonce", offer.Nonce},
			{"expiration", offer.Expiration}, {"filledAmount", offer.FilledAmount},
			{"filledExpectedReturn", offer.FilledExpectedReturn}, {"pendingAmount", offer.PendingAmount},
			{"pendingExpectedReturn", offer.PendingExpectedReturn},
		} {
			if _, err := uintAmount(field.value); err != nil {
				return nil, nil, errors.Errorf("3F offer %d %s: %w", id, field.name, err)
			}
		}
		if !isLive {
			continue
		}
		if offer.ExecutionMode != "PUSH" {
			return nil, nil, errors.Errorf("3F default maker's live offer %d has execution mode %.32q, want PUSH", id, offer.ExecutionMode)
		}
		blocked[auctionID] = true
		auction, exists := auctions[auctionID]
		if !exists {
			return nil, nil, errors.Errorf("live 3F offer %d is on auction %d, which is not listed to bind its funding asset", id, auctionID)
		}
		request, err := address(offer.RequestId)
		if err != nil {
			return nil, nil, errors.Errorf("3F offer %d requestId: %w", id, err)
		}
		if auctionRequest := common.HexToAddress(auction.RequestId); request != auctionRequest {
			return nil, nil, errors.Errorf("3F auction %d: requestId %s differs from offer %d requestId %s", auctionID, auctionRequest.Hex(), id, request.Hex())
		}
		asset, err := depositAsset(auction)
		if err != nil {
			return nil, nil, err
		}
		amount, _ := uintAmount(offer.Amount)
		yield, _ := uintAmount(offer.ExpectedReturn)
		pending, _ := uintAmount(offer.PendingAmount)
		switch {
		case amount.Sign() <= 0:
			return nil, nil, errors.Errorf("live 3F offer %d amount is 0", id)
		case pending.Cmp(amount) > 0:
			return nil, nil, errors.Errorf("live 3F offer %d pendingAmount %s exceeds amount %s", id, pending, amount)
		}
		// Broadcast/authorized principal excludes historical successful fills.
		// Before a pending fill appears, reserve the full offer conservatively.
		if pending.Sign() > 0 && (offer.Status == "ACCEPTED" || offer.Status == "AWAITING_MINT") {
			amount = pending
		}
		live = append(live, liveOffer{dto: offer, id: id, auctionID: auctionID, asset: asset, amount: amount, expectedReturn: yield})
	}
	return live, blocked, nil
}

func liveStatus(status string) (bool, error) {
	switch status {
	case "SUBMITTED", "ACCEPTED", "AWAITING_MINT", "PENDING":
		return true, nil
	case "SUCCEEDED", "FAILED", "NOT_ACCEPTED", "CANCELLED", "CANCELED", "EXPIRED", "REPAID":
		return false, nil
	default:
		return false, errors.Errorf("unknown 3F offer status %.32q", status)
	}
}
