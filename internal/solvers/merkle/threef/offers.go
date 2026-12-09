package threef

import (
	"context"
	"fmt"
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
	// LiveCash, when set, is AvailableCash as it stands while a plan moves the reservations of the
	// other chains that share it.
	LiveCash func() *big.Int
	// Unserved means the committed recipe cannot mint this pair: its offers are withdrawn.
	Unserved bool
}

// offerBot and its pending intents belong to the single solver Run goroutine.
// It never signs or sends a transaction. Send=false performs no API writes.
type offerBot struct {
	Client  offerClient
	pending []*intent
	Send    bool
	// ExpiryBuffer is added to an auction's solve start to set an offer's expiration.
	ExpiryBuffer time.Duration
	// SolveLock is how long before its auction's solve start an unaccepted offer is left as it is.
	SolveLock time.Duration
	Now       func() time.Time
}

type liveOffer struct {
	dto                    threef.OfferDto
	id, auctionID          uint64
	asset                  common.Address
	amount, expectedReturn *big.Int
}

// Tick sizes one market's offers on its own, from the inventory 3F lists for its account.
func (b *offerBot) Tick(ctx context.Context, market offerMarket, auctions []threef.AuctionDto) error {
	if err := validateMarket(market); err != nil {
		return err
	}
	offers, err := b.readOffers(ctx, market.Account)
	if err != nil {
		return err
	}
	_, err = runOffers(ctx, []*offerBook{{bot: b, account: market.Account, chainID: market.ChainID, markets: []offerMarket{market}, auctions: auctions, offers: offers}}, true)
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

func (b *offerBot) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// expiration anchors an offer to the auction's solve start plus the configured buffer, like the
// non-Merkle 3F solver, so it stays live through the solve window and the mint lease after it.
func (b *offerBot) expiration(auction threef.AuctionDto) (string, error) {
	now := b.now()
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
// current price, as in the non-Merkle 3F solver. spare is what the market can still add to the
// offer; below zero the offer holds that much too much, for the market's cash or budget or for an
// auction that solves sooner, and is re-posted smaller under its nonce at the price a new bid of
// that size would carry. It is withdrawn only when nothing is left for it or no re-post can fit.
// limit names the budget or cash figure that spare came from, for the reason.
func (b *offerBot) review(m offerMarket, offer liveOffer, previous *intent, auction threef.AuctionDto, cash, pair, spare *big.Int, limit string) (withdraw string, update *threef.CreateOfferDto, err error) {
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
	}
	stale, err := termsMismatch(m, offer.amount, offer.expectedReturn, auction)
	if err != nil {
		return "", nil, err
	}
	// An offer about to solve is not re-posted for more principal or a better price.
	locked := threefrates.Locked(threefrates.SolveStart(auction.GetSolveStartTime()), b.now(), b.SolveLock)
	if locked {
		spare = minInt(new(big.Int), spare)
	}
	// Either reason withdraws the offer below unless a re-post can carry terms that fit.
	switch {
	case spare.Sign() >= 0 && stale != "":
		withdraw = "terms no longer fit: " + stale
	case spare.Sign() >= 0:
	case cash.Cmp(m.AvailableCash) > 0:
		withdraw = fmt.Sprintf("reserved cash %s exceeds available cash %s", cash, m.AvailableCash)
	case pair.Cmp(m.Budget) > 0:
		withdraw = fmt.Sprintf("reserved budget %s exceeds policy budget %s", pair, m.Budget)
	default:
		held := offer.reservedPrincipal(previous)
		withdraw = fmt.Sprintf("auctions solving earlier leave %s of the %s it holds: %s", nonNegative(new(big.Int).Add(held, spare)), held, limit)
	}
	if stale != "" && spare.Sign() < 0 {
		withdraw += "; terms no longer fit: " + stale
	}
	// A re-post needs an open auction and an intent this market may rewrite.
	if !biddable(auction) || previous != nil && (previous.updateRejected || !previous.matchesMarket(m)) {
		return withdraw, nil, nil
	}
	if previous != nil && previous.Update != nil {
		amount, _ := uintAmount(previous.Update.Amount)
		switch {
		case amount.Cmp(m.MaxPrincipal) > 0:
			return "pending update exceeds remaining mint capacity", nil, nil
		case amount.Cmp(new(big.Int).Add(spare, offer.reservedPrincipal(previous))) > 0:
			return withdraw, nil, nil // the re-post no longer fits: it is not sent again
		}
		return "", previous.Update, nil // outcome unknown: retry the same re-post
	}
	requested, err := requestedAmount(auction)
	if err != nil {
		return "", nil, err
	}
	// The offer's own principal is already reserved, so it counts as available to itself.
	principals := []*big.Int{minInt(new(big.Int).Add(spare, offer.amount), m.MaxPrincipal, requested), offer.amount}
	if spare.Sign() < 0 {
		principals = principals[:1] // the held principal is what no longer fits
	}
	var unfit string
	for _, principal := range principals {
		// An offer is only shrunk when it would otherwise be withdrawn.
		if principal.Sign() <= 0 || principal.Cmp(offer.amount) < 0 && withdraw == "" {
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
		if problem == "" {
			problem = unsignedOfferProblem(candidate, b.Client.Broker())
		}
		if problem != "" {
			if withdraw != "" && problem != stale {
				unfit = fmt.Sprintf("; a re-post of %s does not fit: %s", principal, problem)
			}
			continue
		}
		if stale == "" && principal.Cmp(offer.amount) == 0 && (locked || offer.expectedReturn.Cmp(target) <= 0) {
			return "", nil, nil // already at the best terms
		}
		return "", &candidate, nil
	}
	return withdraw + unfit, nil, nil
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

// inventory lists the maker's live offers and the auctions they answer. An offer that is no longer
// live, cancelled ones included, leaves its auction open to a new bid.
func inventory(maker common.Address, offers []threef.OfferDto, auctions map[uint64]threef.AuctionDto) ([]liveOffer, map[uint64]bool, error) {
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
