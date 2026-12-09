package threef

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/threef"
	"github.com/symbioticfi/vault-solver/internal/observability/tracetest"
)

type fakeClient struct {
	auctions               []threef.AuctionDto
	offers                 []threef.OfferDto
	created                []threef.CreateOfferDto
	cancelled              []uint64
	identityErr, createErr error
	cancelErr              error
	beforeCreate           func(threef.CreateOfferDto)
	createdIDs             map[string]float32
}

func (f *fakeClient) Auctions(context.Context) ([]threef.AuctionDto, error) { return f.auctions, nil }
func (f *fakeClient) Identity(context.Context, common.Address) error        { return f.identityErr }
func (f *fakeClient) Broker() common.Address {
	return common.HexToAddress("0x8000000000000000000000000000000000000008")
}
func (f *fakeClient) Offers(context.Context) ([]threef.OfferDto, error) { return f.offers, nil }
func (f *fakeClient) Create(_ context.Context, offer threef.CreateOfferDto) (*threef.CreateOfferResponseDto, error) {
	if f.beforeCreate != nil {
		f.beforeCreate(offer)
	}
	if f.createdIDs == nil {
		f.createdIDs = make(map[string]float32)
	}
	key := fmt.Sprintf("%v/%s", offer.AuctionId, offer.Nonce)
	id, exists := f.createdIDs[key]
	// A POST under a listed offer's auction and nonce updates that offer.
	for _, listed := range f.offers {
		if !exists && listed.AuctionId == offer.AuctionId && listed.Nonce == offer.Nonce {
			id, exists = listed.Id, true
		}
	}
	if !exists {
		id = float32(15 + len(f.createdIDs))
		f.createdIDs[key] = id
	}
	f.created = append(f.created, offer)
	return &threef.CreateOfferResponseDto{Id: id}, f.createErr
}
func (f *fakeClient) Cancel(_ context.Context, id uint64) (*threef.CancelOfferResponseDto, error) {
	f.cancelled = append(f.cancelled, id)
	if f.cancelErr != nil {
		return nil, f.cancelErr
	}
	return &threef.CancelOfferResponseDto{Id: float32(id), Status: "CANCELLED"}, nil
}

func testMarket() offerMarket {
	request := common.HexToAddress("0x1000000000000000000000000000000000000001")
	return offerMarket{ChainID: 1, Policy: common.HexToAddress("0x50"), Account: common.HexToAddress("0x2000000000000000000000000000000000000002"), Executor: common.HexToAddress("0x3000000000000000000000000000000000000003"), RecipeHash: common.HexToHash("0x04"), Asset: common.HexToAddress("0x5000000000000000000000000000000000000005"), UnderlyingAsset: common.HexToAddress("0x6000000000000000000000000000000000000006"), Budget: big.NewInt(1000000), MinimumYield1e8: big.NewInt(19000), MaxPrincipal: big.NewInt(800001), AvailableCash: big.NewInt(900000), EligibleRequests: map[common.Address]bool{request: true}}
}

func testAuction(m offerMarket, id float32, request common.Address) threef.AuctionDto {
	amount := "10000000"
	deposit := threef.AuctionDepositAssetDto{Address: strings.ToLower(m.Asset.Hex())}
	return threef.AuctionDto{Id: id, RequestId: request.Hex(), Status: "OPEN", RateBasisSeconds: 31536000, AmountRequested: *threef.NewNullableString(&amount), DepositAsset: *threef.NewNullableAuctionDepositAssetDto(&deposit), AdditionalProperties: map[string]any{exactMaxRateKey: "2.0"}}
}

func testOffer(m offerMarket, auctionID float32, status string, amount string) threef.OfferDto {
	return threef.OfferDto{Id: 12, AuctionId: auctionID, Maker: strings.ToLower(m.Account.Hex()), RequestId: common.HexToAddress("0x1000000000000000000000000000000000000001").Hex(), ExecutionMode: "PUSH", Status: status, Amount: amount, ExpectedReturn: "1", FilledAmount: "0", FilledExpectedReturn: "0", PendingAmount: "0", PendingExpectedReturn: "0", Nonce: "10", Expiration: "2000000000"}
}

func testBot(t *testing.T) (*offerBot, *fakeClient, offerMarket) {
	t.Helper()
	m := testMarket()
	client := &fakeClient{auctions: []threef.AuctionDto{testAuction(m, 1, common.HexToAddress("0x1000000000000000000000000000000000000001"))}}
	return &offerBot{Client: client, Send: true, ExpiryBuffer: 5 * time.Minute, Now: func() time.Time { return time.Unix(1900000000, 0) }}, client, m
}

func sameOffer(t *testing.T, first, second threef.CreateOfferDto) bool {
	t.Helper()
	a, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	return string(a) == string(b)
}

func firstRetainedIntent(bot *offerBot) (intent, bool) {
	if len(bot.pending) == 0 {
		return intent{}, false
	}
	return *bot.pending[0], true
}

func TestTickCreatesStorageCompatibleNonce(t *testing.T) {
	bot, client, market := testBot(t)
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 1 {
		t.Fatalf("created %d offers, want one", len(client.created))
	}
	nonce, ok := new(big.Int).SetString(client.created[0].Nonce, 10)
	if !ok || nonce.Sign() <= 0 || !nonce.IsInt64() {
		t.Fatalf("offer nonce must fit positive int64: %q", client.created[0].Nonce)
	}
	saved, found := firstRetainedIntent(bot)
	if !found || saved.Offer.Nonce != client.created[0].Nonce {
		t.Fatalf("submitted nonce not preserved in RAM: found=%v", found)
	}
}

func TestTickRespectsPolicyAndAuctionMinimum(t *testing.T) {
	for _, tc := range []struct {
		name      string
		principal int64
		floor1e8  int64
		maxAPR    string
		basis     float32
		want      string
	}{
		{"auction floor above policy", 100_000_000, 10_000, "100", 31536000, "250000"},
		{"policy floor plus partial-fill margin", 100_000_000, 8_000_000, "1000", 31536000, "8000100"},
		{"ceiling leaves no room for the partial-fill margin", 100_000_000, 8_000_000, "800.0005", 31536000, ""},
		{"ceiling exactly at the policy floor", 100_000_000, 8_000_000, "800", 31536000, ""},
		{"policy floor above auction ceiling", 100_000_000, 8_000_000, "700", 31536000, ""},
		{"no floor bids the daily auction ceiling", 365_000_000, 0, "100", 86400, "10000"},
		{"no floor bids the rounded auction ceiling", 100_001, 0, "100", 31536000, "1000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bot, client, market := testBot(t)
			market.MaxPrincipal = big.NewInt(tc.principal)
			market.Budget, market.AvailableCash = big.NewInt(tc.principal), big.NewInt(tc.principal)
			market.MinimumYield1e8 = big.NewInt(tc.floor1e8)
			auction := &client.auctions[0]
			amount := market.MaxPrincipal.String()
			auction.AmountRequested = *threef.NewNullableString(&amount)
			auction.RateBasisSeconds = tc.basis
			auction.AdditionalProperties[exactMaxRateKey] = tc.maxAPR
			if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(client.created) != 0 {
					t.Fatalf("unexpected offer: %+v", client.created)
				}
				return
			}
			if len(client.created) != 1 || client.created[0].ExpectedReturn != tc.want {
				t.Fatalf("offers = %+v, want expectedReturn %s", client.created, tc.want)
			}
		})
	}
}

func TestTickSizesExactUnsignedPushAndRetainsBeforePost(t *testing.T) {
	b, client, m := testBot(t)
	client.beforeCreate = func(offer threef.CreateOfferDto) {
		saved, found := firstRetainedIntent(b)
		if !found || saved.Offer.Nonce != offer.Nonce {
			t.Fatalf("POST without retained exact intent: %v", found)
		}
	}
	if err := b.Tick(t.Context(), m, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 1 {
		t.Fatalf("creates = %d", len(client.created))
	}
	got := client.created[0]
	if got.Amount != "800001" || got.ExpectedReturn != "155" || got.Maker != strings.ToLower(client.Broker().Hex()) || got.ExecutionMode != nil || got.UseCallback || got.Signature != nil || got.PushAuthorizationSignature != nil || got.ChainId != nil || got.Expiration != "1900000300" {
		t.Fatalf("incorrect unsigned offer: %+v", got)
	}
	if n, ok := new(big.Int).SetString(got.Nonce, 10); !ok || n.Sign() <= 0 {
		t.Fatalf("invalid nonce %q", got.Nonce)
	}
}

func TestTickReservesOtherRequestsAndTargetsBeforeSizing(t *testing.T) {
	for _, status := range []string{"SUBMITTED", "ACCEPTED", "AWAITING_MINT", "PENDING"} {
		t.Run(status, func(t *testing.T) {
			b, client, m := testBot(t)
			other := common.HexToAddress("0x7000000000000000000000000000000000000007")
			client.auctions = append(client.auctions, testAuction(m, 2, other))
			offer := testOffer(m, 2, status, "200000")
			offer.RequestId = other.Hex()
			client.offers = []threef.OfferDto{offer}
			if err := b.Tick(t.Context(), m, client.auctions); err != nil {
				t.Fatal(err)
			}
			if len(client.created) != 1 || client.created[0].Amount != "700000" {
				t.Fatalf("unreserved cash: %+v", client.created)
			}
		})
	}
}

func TestTickAmbiguousPostRetriesExactIntentInProcess(t *testing.T) {
	b, client, m := testBot(t)
	client.createErr = errors.New("timeout after sending")
	if err := b.Tick(t.Context(), m, client.auctions); err == nil {
		t.Fatal("expected uncertain POST error")
	}
	b.Now = func() time.Time { return time.Unix(2000000000, 0) }
	client.createErr = nil
	if err := b.Tick(t.Context(), m, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 2 || !sameOffer(t, client.created[0], client.created[1]) {
		t.Fatalf("retry changed the original request: %+v", client.created)
	}
	created := client.created[0]
	offer := testOffer(m, 1, "AWAITING_MINT", created.Amount)
	offer.Id = 15
	offer.Nonce, offer.ExpectedReturn, offer.Expiration = created.Nonce, created.ExpectedReturn, created.Expiration
	client.offers = []threef.OfferDto{offer}
	if err := b.Tick(t.Context(), m, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 2 || len(client.cancelled) != 0 {
		t.Fatal("accepted offer changed in process")
	}
}

func TestTickRetainsUncertain64BitNonce(t *testing.T) {
	bot, client, market := testBot(t)
	nonce := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 64), big.NewInt(1)).String()
	offer := *threef.NewCreateOfferDto(1, strings.ToLower(client.Broker().Hex()), "500000", "95", nonce, "1900000300", false)
	pending := newIntent(market, common.HexToAddress(client.auctions[0].RequestId), offer)
	bot.pending = []*intent{pending}
	client.createErr = errors.New("uncertain submission")
	if err := bot.Tick(t.Context(), market, client.auctions); err == nil {
		t.Fatal("missing submission error")
	}
	saved, found := firstRetainedIntent(bot)
	if !found || saved.Offer.Nonce != nonce {
		t.Fatalf("uncertain 64-bit nonce was replaced: found=%v", found)
	}
}

func TestTickRepeatedFailureKeepsOriginalIntent(t *testing.T) {
	bot, client, market := testBot(t)
	client.createErr = errors.New("HTTP 500")
	for range 3 {
		if err := bot.Tick(t.Context(), market, client.auctions); err == nil {
			t.Fatal("missing POST failure")
		}
	}
	if len(client.created) != 3 {
		t.Fatalf("got %d POSTs, want three identical attempts", len(client.created))
	}
	for _, offer := range client.created[1:] {
		if !sameOffer(t, offer, client.created[0]) {
			t.Fatal("retry changed the offer identity or terms")
		}
	}
}

func TestTickDoesNotRetryConfirmedOfferMissingFromInventory(t *testing.T) {
	bot, client, market := testBot(t)
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 1 {
		t.Fatal("confirmed offer was reposted")
	}
}

func TestTickDoesNotRetryOutsideCurrentPolicy(t *testing.T) {
	for _, change := range []string{"minimum", "budget", "cash", "eligibility"} {
		t.Run(change, func(t *testing.T) {
			bot, client, market := testBot(t)
			client.createErr = errors.New("lost response")
			if err := bot.Tick(t.Context(), market, client.auctions); err == nil {
				t.Fatal("missing initial POST failure")
			}
			switch change {
			case "minimum":
				market.MinimumYield1e8 = big.NewInt(99_000_000)
			case "budget":
				market.Budget = new(big.Int)
			case "cash":
				market.AvailableCash = new(big.Int)
			case "eligibility":
				market.EligibleRequests = nil
			}
			_ = bot.Tick(t.Context(), market, client.auctions)
			if len(client.created) != 1 {
				t.Fatal("retry submitted an offer outside the current policy")
			}
		})
	}
}

func TestTickOnlyClearsDefiniteInitialRejections(t *testing.T) {
	for _, tc := range []struct {
		name    string
		initial int
		retry   bool
	}{
		{"initial bad request", 400, false},
		{"initial forbidden", 403, false},
		{"ambiguous server error", 500, false},
		{"ambiguous timeout", 408, false},
		{"rejected retry after server error", 500, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bot, client, market := testBot(t)
			client.createErr = &apiStatusError{status: tc.initial, operation: "create offer"}
			if err := bot.Tick(t.Context(), market, client.auctions); err == nil {
				t.Fatal("missing rejection")
			}
			if tc.retry {
				client.createErr = &apiStatusError{status: 400, operation: "create offer"}
				if err := bot.Tick(t.Context(), market, client.auctions); err == nil {
					t.Fatal("missing retry rejection")
				}
			}
			saved, found := firstRetainedIntent(bot)
			wantRetained := tc.initial == 500 || tc.initial == 408
			if found != wantRetained {
				t.Fatalf("retained=%v, want %v", found, wantRetained)
			}
			if found && saved.Offer.Nonce != client.created[0].Nonce {
				t.Fatal("rejection changed the unresolved offer identity")
			}
			if !found {
				client.createErr = nil
				if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
					t.Fatal(err)
				}
				if len(client.created) != 2 || client.created[1].Nonce == client.created[0].Nonce {
					t.Fatal("definite rejection prevented the next offer")
				}
			}
		})
	}
}

func TestTickSimulationAndWrongMakerCannotMutate(t *testing.T) {
	b, client, m := testBot(t)
	b.Send = false
	client.offers = []threef.OfferDto{testOffer(m, 1, "SUBMITTED", "10000000")}
	if err := b.Tick(t.Context(), m, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created)+len(client.cancelled) != 0 {
		t.Fatal("simulation mutated upstream")
	}
	b, client, m = testBot(t)
	foreign := testOffer(m, 1, "SUBMITTED", "10000000")
	foreign.Maker = m.Executor.Hex()
	client.offers = []threef.OfferDto{foreign}
	if err := b.Tick(t.Context(), m, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 1 || len(client.cancelled) != 0 {
		t.Fatal("foreign maker affected default maker")
	}
	client.identityErr = errors.New("default maker mismatch")
	if err := b.Tick(t.Context(), m, client.auctions); err == nil {
		t.Fatal("identity failure ignored")
	}
}

func TestTickExactYieldBoundsAndMissingBinding(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*fakeClient, *offerMarket)
		wantError bool
	}{
		{"below rounded ceil", func(c *fakeClient, m *offerMarket) { c.auctions[0].AdditionalProperties["exactMaxRate"] = "1.9" }, false},
		{"bad decimal", func(c *fakeClient, m *offerMarket) { c.auctions[0].AdditionalProperties["exactMaxRate"] = "NaN" }, true},
		{"unattested request", func(c *fakeClient, m *offerMarket) { m.EligibleRequests = nil }, false},
		{"unknown reservation asset", func(c *fakeClient, m *offerMarket) {
			c.offers = []threef.OfferDto{testOffer(*m, 2, "SUBMITTED", "200000")}
		}, true},
		{"bad amount", func(c *fakeClient, m *offerMarket) { c.offers = []threef.OfferDto{testOffer(*m, 1, "ACCEPTED", "1e6")} }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, c, m := testBot(t)
			tc.change(c, &m)
			err := b.Tick(t.Context(), m, c.auctions)
			if (err != nil) != tc.wantError {
				t.Fatalf("error = %v", err)
			}
			if len(c.created) != 0 {
				t.Fatalf("unsafe create: %+v", c.created)
			}
		})
	}
}

// An unaccepted offer above the market's cash is re-posted at what fits, under its own nonce.
func TestTickShrinksSubmittedOvercommitButNeverAccepted(t *testing.T) {
	for _, status := range []string{"SUBMITTED", "ACCEPTED", "AWAITING_MINT"} {
		t.Run(status, func(t *testing.T) {
			b, c, m := testBot(t)
			c.offers = []threef.OfferDto{testOffer(m, 1, status, "950000")}
			if err := b.Tick(t.Context(), m, c.auctions); err != nil {
				t.Fatal(err)
			}
			want := 0
			if status == "SUBMITTED" {
				want = 1
			}
			if len(c.cancelled) != 0 || len(c.created) != want {
				t.Fatalf("created %d cancelled %d", len(c.created), len(c.cancelled))
			}
			// 900000 of cash is there; the request's 800001 cap is lower still.
			if want == 1 && (c.created[0].Amount != "800001" || c.created[0].Nonce != "10") {
				t.Fatalf("re-post = %+v, want 800001 under nonce 10", c.created[0])
			}
		})
	}
}

func TestTickRecordsCancellationAfterConfirmation(t *testing.T) {
	rec := tracetest.Install(t)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "confirmed"},
		{name: "failed", err: errors.New("cancel request failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bot, client, market := testBot(t)
			market.AvailableCash = new(big.Int) // nothing is left for the offer, so it cannot be re-posted smaller
			client.offers = []threef.OfferDto{testOffer(market, 1, "SUBMITTED", "950000")}
			client.cancelErr = tc.err
			ctx, end := tracer.Start(t.Context(), tc.name)
			err := bot.Tick(ctx, market, client.auctions)
			end(err)
			if !errors.Is(err, tc.err) {
				t.Fatalf("cancel error = %v, want %v", err, tc.err)
			}
			var reasons []string
			for _, event := range tracetest.Ended(t, rec, tc.name).Events() {
				attrs := make(map[string]string)
				for _, kv := range event.Attributes {
					attrs[string(kv.Key)] = kv.Value.AsString()
				}
				if event.Name == "declined" && attrs["decision"] == "offer_cancelled" {
					reasons = append(reasons, attrs["reason"])
				}
			}
			if tc.err != nil && len(reasons) != 0 || tc.err == nil && (len(reasons) != 1 || !strings.Contains(reasons[0], "reserved cash 950000 exceeds available cash 0")) {
				t.Fatalf("cancellation events = %q", reasons)
			}
		})
	}
}

func TestTickReservesMultiplePendingFillsWithoutHistoricalDoubleCount(t *testing.T) {
	for _, status := range []string{"ACCEPTED", "AWAITING_MINT"} {
		t.Run(status, func(t *testing.T) {
			b, c, m := testBot(t)
			other := common.HexToAddress("0x7000000000000000000000000000000000000007")
			c.auctions = append(c.auctions, testAuction(m, 2, other))
			first := testOffer(m, 2, status, "500000")
			first.RequestId, first.PendingAmount, first.FilledAmount = other.Hex(), "100000", "400000"
			second := first
			second.Id, second.PendingAmount, second.FilledAmount = 13, "200000", "300000"
			c.offers = []threef.OfferDto{first, second}
			if err := b.Tick(t.Context(), m, c.auctions); err != nil {
				t.Fatal(err)
			}
			if len(c.created) != 1 || c.created[0].Amount != "600000" {
				t.Fatalf("pending fills were not reserved exactly once: %+v", c.created)
			}
		})
	}
}

func TestTickRejectsUnexecutableNativeQuantities(t *testing.T) {
	for _, field := range []string{"principal", "yield"} {
		t.Run(field, func(t *testing.T) {
			b, c, m := testBot(t)
			tooLarge := new(big.Int).Lsh(big.NewInt(1), 128)
			if field == "principal" {
				m.Budget, m.AvailableCash, m.MaxPrincipal = tooLarge, tooLarge, tooLarge
				amount := tooLarge.String()
				c.auctions[0].AmountRequested = *threef.NewNullableString(&amount)
			} else {
				m.MinimumYield1e8 = new(big.Int).Lsh(big.NewInt(1), 255)
			}
			if err := b.Tick(t.Context(), m, c.auctions); err != nil {
				t.Fatal(err)
			}
			if len(c.created) != 0 {
				t.Fatalf("unexecutable %s was offered", field)
			}
		})
	}
}

func TestFitsTermsNativeAuthorizationBounds(t *testing.T) {
	m := testMarket()
	maximum := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1))
	m.MaxPrincipal, m.MinimumYield1e8 = maximum, new(big.Int)
	auction := threef.AuctionDto{AdditionalProperties: map[string]any{exactMaxRateKey: "10000"}}
	mismatch, err := termsMismatch(m, maximum, maximum, auction)
	if err != nil || mismatch != "" {
		t.Fatalf("uint128 boundary rejected: %q %v", mismatch, err)
	}
	tooLarge := new(big.Int).Add(maximum, big.NewInt(1))
	m.MaxPrincipal = tooLarge
	for _, pair := range [][2]*big.Int{{tooLarge, big.NewInt(1)}, {big.NewInt(1), tooLarge}} {
		mismatch, err = termsMismatch(m, pair[0], pair[1], auction)
		if err != nil || !strings.Contains(mismatch, "exceeds uint128") {
			t.Fatalf("unexecutable native authorization accepted: %q %v", mismatch, err)
		}
	}
}

func TestTermsMismatchNamesBound(t *testing.T) {
	m := testMarket()
	m.MaxPrincipal, m.MinimumYield1e8 = big.NewInt(1000000000), big.NewInt(1000000)
	auction := threef.AuctionDto{RateBasisSeconds: 31536000, AdditionalProperties: map[string]any{exactMaxRateKey: "1500"}}
	for _, tc := range []struct {
		name             string
		principal, yield int64
		want             string
	}{
		{"zero yield", 1000000000, 0, "principal 1000000000 and return 0 must be positive"},
		{"above maxPrincipal", 1000000001, 150000000, "principal 1000000001 exceeds maxPrincipal 1000000000"},
		{"below policy floor", 1000000000, 9999999, "return 9999999 is below policy minimum 10000000"},
		{"at the floor without the partial-fill margin", 1000000000, 10000000, "return 10000000 is below 10001000, the policy minimum plus the partial-fill margin"},
		{"below auction floor", 1000000000, 37499999, "return 37499999 is below auction minimum 37500000"},
		{"above auction ceiling", 1000000000, 150000001, "return 150000001 exceeds auction maximum 150000000"},
		{"fits", 1000000000, 150000000, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := termsMismatch(m, big.NewInt(tc.principal), big.NewInt(tc.yield), auction)
			if err != nil || got != tc.want {
				t.Fatalf("mismatch=%q err=%v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestFitsTermsAuctionRateBasis(t *testing.T) {
	for _, tc := range []struct {
		name      string
		basis     float32
		yield     int64
		wantFits  bool
		wantError bool
	}{
		{"annual ceiling", 31536000, 150000000, true, false},
		{"annual above ceiling", 31536000, 150000001, false, false},
		{"daily ceiling", 86400, 410958, true, false},
		{"daily above ceiling", 86400, 410959, false, false},
		{"annual floor", 31536000, 37500000, true, false},
		{"below annual floor", 31536000, 37499999, false, false},
		{"daily rounded floor", 86400, 102740, true, false},
		{"below daily rounded floor", 86400, 102739, false, false},
		{"daily cannot use annual yield", 86400, 150000000, false, false},
		{"absent basis", 0, 150000000, true, false},
		{"negative basis", -1, 1, false, true},
		{"fractional basis", 0.5, 1, false, true},
		{"nonfinite basis", float32(math.Inf(1)), 1, false, true},
		{"NaN basis", float32(math.NaN()), 1, false, true},
		{"overflow basis", float32(math.Exp2(63)), 1, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testMarket()
			m.MaxPrincipal, m.MinimumYield1e8 = big.NewInt(1000000000), new(big.Int)
			auction := threef.AuctionDto{RateBasisSeconds: tc.basis, AdditionalProperties: map[string]any{exactMaxRateKey: "1500"}}
			mismatch, err := termsMismatch(m, m.MaxPrincipal, big.NewInt(tc.yield), auction)
			if fits := mismatch == "" && err == nil; fits != tc.wantFits || (err != nil) != tc.wantError {
				t.Fatalf("mismatch=%q, err=%v", mismatch, err)
			}
		})
	}
}

func TestTickPreservesRetainedSubmittedOfferForAnotherFundingPair(t *testing.T) {
	b, c, m := testBot(t)
	if err := b.Tick(t.Context(), m, c.auctions); err != nil {
		t.Fatal(err)
	}
	created := c.created[0]
	row := testOffer(m, 1, "SUBMITTED", created.Amount)
	row.Id, row.Nonce, row.ExpectedReturn, row.Expiration = 15, created.Nonce, created.ExpectedReturn, created.Expiration
	c.offers = []threef.OfferDto{row}
	m.Asset = common.HexToAddress("0x9000000000000000000000000000000000000009")
	if err := b.Tick(t.Context(), m, c.auctions); err != nil {
		t.Fatal(err)
	}
	if len(c.cancelled) != 0 || len(c.created) != 1 {
		t.Fatal("another funding pair mutated the retained intent")
	}
}

func TestTickIgnoresKnownDifferentFundingAsset(t *testing.T) {
	b, c, m := testBot(t)
	other := common.HexToAddress("0x7000000000000000000000000000000000000007")
	foreign := m
	foreign.Asset = common.HexToAddress("0x9000000000000000000000000000000000000009")
	c.auctions = append(c.auctions, testAuction(foreign, 2, other))
	offer := testOffer(m, 2, "ACCEPTED", "999999999")
	offer.RequestId = other.Hex()
	c.offers = []threef.OfferDto{offer}
	if err := b.Tick(t.Context(), m, c.auctions); err != nil {
		t.Fatal(err)
	}
	if len(c.created) != 1 || c.created[0].Amount != "800001" {
		t.Fatal("different funding asset incorrectly consumed current token cash")
	}
}

func TestTickReservesCapacityAcrossBotAuctions(t *testing.T) {
	for _, status := range []string{"SUBMITTED", "ACCEPTED", "AWAITING_MINT"} {
		t.Run(status, func(t *testing.T) {
			b, c, m := testBot(t)
			m.Budget, m.AvailableCash = big.NewInt(550000), big.NewInt(600000)
			c.auctions = nil
			for i := range 4 {
				request := common.BigToAddress(big.NewInt(int64(i + 100)))
				m.EligibleRequests[request] = true
				auction := testAuction(m, float32(i+1), request)
				amount := "200000"
				auction.AmountRequested = *threef.NewNullableString(&amount)
				// Dust principals need a ceiling above the floor to fit the two-unit partial-fill margin.
				auction.AdditionalProperties[exactMaxRateKey] = "3.0"
				c.auctions = append(c.auctions, auction)
			}
			// One pass bids on every auction it has capacity for, each on what the ones before left.
			if err := b.Tick(t.Context(), m, c.auctions); err != nil {
				t.Fatal(err)
			}
			for i, want := range []string{"200000", "200000", "150000"} {
				if len(c.created) != 3 || c.created[i].Amount != want || c.created[i].AuctionId != float32(i+1) {
					t.Fatalf("offer %d must use remaining capacity: %+v", i, c.created)
				}
				created := c.created[i]
				row := testOffer(m, created.AuctionId, status, created.Amount)
				row.Id, row.RequestId = float32(15+i), c.auctions[i].RequestId
				row.Nonce, row.ExpectedReturn, row.Expiration = created.Nonce, created.ExpectedReturn, created.Expiration
				c.offers = append(c.offers, row)
			}
			if err := b.Tick(t.Context(), m, c.auctions); err != nil {
				t.Fatal(err)
			}
			if len(c.created) != 3 || len(c.cancelled) != 0 {
				t.Fatalf("fully reserved budget must stop new offers: %+v", c.created)
			}
			if len(b.pending) != 3 {
				t.Fatalf("must retain every live offer: saved=%d", len(b.pending))
			}
		})
	}
}

func TestTickSharesCashAcrossPairsWithoutCancellingOtherPair(t *testing.T) {
	for _, differentToken := range []bool{false, true} {
		t.Run(strconv.FormatBool(differentToken), func(t *testing.T) {
			b, c, first := testBot(t)
			first.MaxPrincipal = big.NewInt(400000)
			if err := b.Tick(t.Context(), first, c.auctions); err != nil {
				t.Fatal(err)
			}
			created := c.created[0]
			row := testOffer(first, 1, "SUBMITTED", created.Amount)
			row.Id, row.Nonce, row.ExpectedReturn, row.Expiration = 15, created.Nonce, created.ExpectedReturn, created.Expiration
			c.offers = []threef.OfferDto{row}
			second := first
			second.UnderlyingAsset = common.HexToAddress("0x99")
			second.Budget, second.AvailableCash, second.MaxPrincipal = big.NewInt(800000), big.NewInt(900000), big.NewInt(800000)
			if differentToken {
				second.Asset = common.HexToAddress("0xaa")
			}
			request := common.HexToAddress("0xbb")
			second.EligibleRequests = map[common.Address]bool{request: true}
			c.auctions = append(c.auctions, testAuction(second, 2, request))
			if err := b.Tick(t.Context(), second, c.auctions); err != nil {
				t.Fatal(err)
			}
			want := "500000"
			if differentToken {
				want = "800000"
			}
			if len(c.cancelled) != 0 || len(c.created) != 2 || c.created[1].Amount != want {
				t.Fatalf("incorrect cross-pair reservations: created=%+v cancelled=%v", c.created, c.cancelled)
			}
		})
	}
}

func TestTickRetryReservesOtherOffersAndPreservesTheirIntents(t *testing.T) {
	for _, failure := range []int{400, 500} {
		t.Run(strconv.Itoa(failure), func(t *testing.T) {
			b, c, m := testBot(t)
			m.MaxPrincipal = big.NewInt(400000)
			other := common.HexToAddress("0x99")
			m.EligibleRequests[other] = true
			if err := b.Tick(t.Context(), m, c.auctions); err != nil {
				t.Fatal(err)
			}
			// The second auction opens once the first offer is in.
			c.auctions = append(c.auctions, testAuction(m, 2, other))
			created := c.created[0]
			row := testOffer(m, 1, "ACCEPTED", created.Amount)
			row.Id, row.Nonce, row.ExpectedReturn, row.Expiration = 15, created.Nonce, created.ExpectedReturn, created.Expiration
			c.offers = []threef.OfferDto{row}
			c.createErr = &apiStatusError{status: failure, operation: "create offer"}
			if err := b.Tick(t.Context(), m, c.auctions); err == nil {
				t.Fatal("missing submission failure")
			}
			pending := b.pending
			want := 1
			if failure == 500 {
				want = 2
			}
			if len(pending) != want || !sameOffer(t, pending[0].Offer, created) {
				t.Fatalf("other RAM intent lost on rejection: count=%d", len(pending))
			}
			if failure == 400 {
				return
			}
			// Retry must subtract the existing 400000 offer from cash too.
			m.AvailableCash = big.NewInt(700000)
			if err := b.Tick(t.Context(), m, c.auctions); err == nil || len(c.created) != 2 {
				t.Fatal("retried while aggregate commitments exceeded cash")
			}
			m.AvailableCash = big.NewInt(900000)
			c.createErr = nil
			if err := b.Tick(t.Context(), m, c.auctions); err != nil {
				t.Fatal(err)
			}
			if len(c.created) != 3 || !sameOffer(t, c.created[1], c.created[2]) {
				t.Fatal("retry changed the second auction's intent")
			}
		})
	}
}

func TestTickReservesOtherRecipeIntentWithoutBlockingNewAuctions(t *testing.T) {
	for _, status := range []string{"SUBMITTED", "ACCEPTED", "AWAITING_MINT", "PENDING", "unresolved", "SUCCEEDED"} {
		t.Run(status, func(t *testing.T) {
			b, c, first := testBot(t)
			if err := b.Tick(t.Context(), first, c.auctions); err != nil {
				t.Fatal(err)
			}
			created := c.created[0]
			row := testOffer(first, 1, status, created.Amount)
			row.Id, row.Nonce, row.ExpectedReturn, row.Expiration = 15, created.Nonce, created.ExpectedReturn, created.Expiration
			if status != "unresolved" {
				c.offers = []threef.OfferDto{row}
			}
			second := first
			second.Executor = common.HexToAddress("0x11")
			second.UnderlyingAsset = common.HexToAddress("0x12")
			request := common.HexToAddress("0x13")
			second.EligibleRequests = map[common.Address]bool{request: true}
			c.auctions = append(c.auctions, testAuction(second, 2, request))
			// Dust principals need a ceiling above the floor to fit the two-unit partial-fill margin.
			c.auctions[1].AdditionalProperties[exactMaxRateKey] = "3.0"
			if status == "SUCCEEDED" {
				c.auctions[0].Status = "SOLVED"
			}
			if err := b.Tick(t.Context(), second, c.auctions); err != nil {
				t.Fatal(err)
			}
			if len(c.cancelled) != 0 || len(c.created) != 2 {
				t.Fatal("another recipe blocked new auction or cancelled the original")
			}
			want := "99999" // Shared cash, separate pair budget.
			if status == "SUCCEEDED" {
				want = "800001"
			}
			if c.created[1].Amount != want {
				t.Fatalf("amount = %s, want %s", c.created[1].Amount, want)
			}
			pending := b.pending
			if status != "SUCCEEDED" && (len(pending) != 2 || pending[0].Executor != first.Executor || pending[0].Offer.Nonce != created.Nonce) {
				t.Fatal("another recipe rewrote retained intent")
			}
			if status == "SUCCEEDED" && (len(pending) != 1 || pending[0].Executor != second.Executor) {
				t.Fatal("terminal intent was not released")
			}
		})
	}
}

func TestTickDoesNotCancelAnotherMarketUIOfferAgainstCurrentPairBudget(t *testing.T) {
	b, c, m := testBot(t)
	other := common.HexToAddress("0x13")
	c.auctions = append(c.auctions, testAuction(m, 2, other))
	// Dust principals need a ceiling above the floor to fit the two-unit partial-fill margin.
	c.auctions[0].AdditionalProperties[exactMaxRateKey] = "3.0"
	row := testOffer(m, 2, "SUBMITTED", "700000")
	row.RequestId = other.Hex()
	c.offers = []threef.OfferDto{row}
	m.Budget = big.NewInt(100000)
	if err := b.Tick(t.Context(), m, c.auctions); err != nil {
		t.Fatal(err)
	}
	if len(c.cancelled) != 0 || len(c.created) != 1 || c.created[0].Amount != "100000" {
		t.Fatal("current pair budget incorrectly reserved a different market commitment")
	}
}

func TestPairBudgetDoesNotReserveAnotherUnderlying(t *testing.T) {
	b, c, m := testBot(t)
	m.Budget = big.NewInt(100000)
	m.AvailableCash = big.NewInt(900000)
	other := common.HexToAddress("0x777")
	c.auctions = append(c.auctions, testAuction(m, 2, other))
	// Dust principals need a ceiling above the floor to fit the two-unit partial-fill margin.
	c.auctions[0].AdditionalProperties[exactMaxRateKey] = "3.0"
	offer := testOffer(m, 2, "AWAITING_MINT", "200000")
	offer.RequestId = other.Hex()
	c.offers = []threef.OfferDto{offer}
	if err := b.Tick(t.Context(), m, c.auctions); err != nil {
		t.Fatal(err)
	}
	if len(c.created) != 1 || c.created[0].Amount != "100000" {
		t.Fatalf("foreign underlying consumed this pair budget: %+v", c.created)
	}
}

// A budget-consuming native check cannot attest UI ownership at zero budget.
// Durable ownership still authorizes cancellation; accepted rows are immutable.
func TestZeroBudgetCancellationRequiresDurableOwnership(t *testing.T) {
	for _, owned := range []bool{false, true} {
		for _, status := range []string{"SUBMITTED", "AWAITING_MINT"} {
			t.Run(fmt.Sprintf("owned%v/%s", owned, status), func(t *testing.T) {
				b, c, m := testBot(t)
				row := testOffer(m, 1, status, "100")
				if owned {
					if err := b.Tick(t.Context(), m, c.auctions); err != nil {
						t.Fatal(err)
					}
					created := c.created[0]
					row = testOffer(m, 1, status, created.Amount)
					row.Id, row.Nonce, row.ExpectedReturn, row.Expiration = 15, created.Nonce, created.ExpectedReturn, created.Expiration
				}
				c.offers = []threef.OfferDto{row}
				m.Budget = new(big.Int)
				m.EligibleRequests = map[common.Address]bool{}
				createdBefore := len(c.created)
				if err := b.Tick(t.Context(), m, c.auctions); err != nil {
					t.Fatal(err)
				}
				want := 0
				if owned && status == "SUBMITTED" {
					want = 1
				}
				if len(c.cancelled) != want || len(c.created) != createdBefore {
					t.Fatalf("zero-budget ownership policy violated: cancelled=%v created=%d", c.cancelled, len(c.created))
				}
			})
		}
	}
}

func TestReviewNamesWithdrawalCondition(t *testing.T) {
	request := common.HexToAddress("0x1000000000000000000000000000000000000001")
	auction := testAuction(testMarket(), 1, request)
	// Dust principals need a ceiling above the floor to fit the two-unit partial-fill margin.
	auction.AdditionalProperties[exactMaxRateKey] = "3.0"
	amount := big.NewInt(100000)
	_, maximum, err := auctionReturnBounds(amount, auction)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func(*offerMarket, *liveOffer, **intent, *big.Int, *big.Int)
		want string
		// spare is what the market can still add to the offer; below zero the offer holds too much.
		spare int64
		// shrunk is the principal the offer is re-posted at, "" when it is not re-posted smaller.
		shrunk string
	}{
		{name: "fits", edit: func(*offerMarket, *liveOffer, **intent, *big.Int, *big.Int) {}},
		{name: "not managed by this market", edit: func(m *offerMarket, _ *liveOffer, _ **intent, _, _ *big.Int) {
			m.EligibleRequests = map[common.Address]bool{}
		}, want: ""},
		{name: "recipe changed", edit: func(m *offerMarket, _ *liveOffer, previous **intent, _, _ *big.Int) {
			*previous = newIntent(*m, request, threef.CreateOfferDto{})
			(*previous).RecipeHash = common.HexToHash("0x05")
		}, want: "intent recipe hash " + common.HexToHash("0x05").Hex() + " no longer matches market recipe hash " + common.HexToHash("0x04").Hex()},
		{name: "request no longer eligible", edit: func(m *offerMarket, _ *liveOffer, previous **intent, _, _ *big.Int) {
			*previous = newIntent(*m, request, threef.CreateOfferDto{})
			m.EligibleRequests = map[common.Address]bool{}
		}, want: "request " + request.Hex() + " is no longer eligible for this market"},
		{name: "other funding asset", edit: func(_ *offerMarket, offer *liveOffer, _ **intent, cash, _ *big.Int) {
			offer.asset = common.HexToAddress("0x07")
			cash.SetInt64(1 << 40)
		}, want: ""},
		{name: "cash short by less than the offer", edit: func(_ *offerMarket, _ *liveOffer, _ **intent, cash, _ *big.Int) {
			cash.SetInt64(900001)
		}, spare: -1, shrunk: "99999"},
		{name: "cash short by the whole offer", edit: func(_ *offerMarket, _ *liveOffer, _ **intent, cash, _ *big.Int) {
			cash.SetInt64(1000000)
		}, want: "reserved cash 1000000 exceeds available cash 900000", spare: -100000},
		{name: "budget short by the whole offer", edit: func(_ *offerMarket, _ *liveOffer, _ **intent, _, pair *big.Int) {
			pair.SetInt64(1100000)
		}, want: "reserved budget 1100000 exceeds policy budget 1000000", spare: -100000},
		{name: "part owed to an auction solving sooner", edit: func(*offerMarket, *liveOffer, **intent, *big.Int, *big.Int) {}, spare: -40000, shrunk: "60000"},
		{name: "all owed to an auction solving sooner", edit: func(*offerMarket, *liveOffer, **intent, *big.Int, *big.Int) {},
			want: "auctions solving earlier leave 0 of the 100000 it holds: cash 900000, 900000 reserved by other offers", spare: -100000},
		{name: "a smaller re-post 3F refused before", edit: func(m *offerMarket, _ *liveOffer, previous **intent, _, _ *big.Int) {
			*previous = newIntent(*m, request, threef.CreateOfferDto{})
			(*previous).updateRejected = true
		}, want: "auctions solving earlier leave 60000 of the 100000 it holds: cash 900000, 900000 reserved by other offers", spare: -40000},
		{name: "terms that a re-post can fix are not withdrawn", edit: func(_ *offerMarket, offer *liveOffer, _ **intent, _, _ *big.Int) {
			offer.expectedReturn = new(big.Int).Add(maximum, big.NewInt(1))
		}, want: ""},
		{name: "terms no price can fix", edit: func(m *offerMarket, _ *liveOffer, _ **intent, _, _ *big.Int) {
			m.MinimumYield1e8 = big.NewInt(40000) // 40 on 100000, above the auction maximum of 30
		}, want: "terms no longer fit: return " + maximum.String() + " is below policy minimum 40; a re-post of 100000 does not fit: return 42 exceeds auction maximum " + maximum.String()},
		{name: "no room for the partial-fill margin", edit: func(m *offerMarket, _ *liveOffer, _ **intent, _, _ *big.Int) {
			m.MinimumYield1e8 = big.NewInt(30000) // floor 30 equals the auction maximum, margin needs 32
		}, want: "terms no longer fit: return " + maximum.String() + " is below 32, the policy minimum plus the partial-fill margin"},
		{name: "stale terms on a closed auction", edit: func(_ *offerMarket, offer *liveOffer, _ **intent, _, _ *big.Int) {
			offer.dto.Status, offer.expectedReturn = "CLOSED", new(big.Int).Add(maximum, big.NewInt(1))
		}, want: "terms no longer fit: return " + new(big.Int).Add(maximum, big.NewInt(1)).String() + " exceeds auction maximum " + maximum.String()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testMarket()
			offer := liveOffer{dto: threef.OfferDto{RequestId: request.Hex(), AuctionId: 1, Nonce: "10"}, id: 12, auctionID: 1, asset: m.Asset, amount: amount, expectedReturn: maximum}
			var previous *intent
			cash, pair := big.NewInt(100000), big.NewInt(100000)
			tc.edit(&m, &offer, &previous, cash, pair)
			reviewed := auction
			if offer.dto.Status == "CLOSED" { // the case closes the auction, not the offer
				reviewed.Status = "CLOSED"
			}
			bot := &offerBot{Client: &fakeClient{}, ExpiryBuffer: time.Hour, SolveLock: 5 * time.Minute}
			got, update, err := bot.review(m, offer, previous, reviewed, cash, pair, big.NewInt(tc.spare), "cash 900000, 900000 reserved by other offers")
			if err != nil || got != tc.want {
				t.Fatalf("reason=%q err=%v, want %q", got, err, tc.want)
			}
			if tc.shrunk != "" && (update == nil || update.Amount != tc.shrunk || update.Nonce != "10") {
				t.Fatalf("update = %+v, want principal %s under the offer's nonce", update, tc.shrunk)
			}
		})
	}
}

func TestInventoryNamesFailedCheck(t *testing.T) {
	m := testMarket()
	request := common.HexToAddress("0x1000000000000000000000000000000000000001")
	other := common.HexToAddress("0x7000000000000000000000000000000000000007")
	auctions := map[uint64]threef.AuctionDto{1: testAuction(m, 1, request)}
	for _, tc := range []struct {
		name string
		edit func(*threef.OfferDto)
		want string
	}{
		{"request mismatch", func(o *threef.OfferDto) { o.RequestId = other.Hex() }, "3F auction 1: requestId " + request.Hex() + " differs from offer 12 requestId " + other.Hex()},
		{"unlisted auction", func(o *threef.OfferDto) { o.AuctionId = 2 }, "live 3F offer 12 is on auction 2, which is not listed"},
		{"non-PUSH", func(o *threef.OfferDto) { o.ExecutionMode = "PULL" }, `live offer 12 has execution mode "PULL", want PUSH`},
		{"pending above amount", func(o *threef.OfferDto) { o.PendingAmount = "47" }, "live 3F offer 12 pendingAmount 47 exceeds amount 46"},
		{"bad quantity", func(o *threef.OfferDto) { o.Nonce = "x" }, `3F offer 12 nonce: "x" is not a canonical uint256 decimal`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offer := testOffer(m, 1, "SUBMITTED", "46")
			tc.edit(&offer)
			_, _, err := inventory(m.Account, []threef.OfferDto{offer}, auctions)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("inventory err = %v, want %q", err, tc.want)
			}
		})
	}
}

// listed is the API row 3F would show for an offer this bot posted.
func listed(m offerMarket, id float32, posted threef.CreateOfferDto, status string) threef.OfferDto {
	row := testOffer(m, posted.AuctionId, status, posted.Amount)
	row.Id, row.ExpectedReturn, row.Nonce, row.Expiration = id, posted.ExpectedReturn, posted.Nonce, posted.Expiration
	return row
}

func TestTickAnchorsExpirationToSolveStart(t *testing.T) {
	for _, tc := range []struct{ name, solveStart, want string }{
		{"future solve start", "2030-03-17T18:00:00Z", "1900002300"}, // 1900000800 + 25 minutes
		{"past solve start", "2020-01-01T00:00:00Z", "1900001500"},
		{"missing solve start", "", "1900001500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bot, client, market := testBot(t)
			bot.ExpiryBuffer = 25 * time.Minute
			if tc.solveStart != "" {
				client.auctions[0].SolveStartTime = *threef.NewNullableString(&tc.solveStart)
			}
			if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
				t.Fatal(err)
			}
			if len(client.created) != 1 || client.created[0].Expiration != tc.want {
				t.Fatalf("offers = %+v, want expiration %s", client.created, tc.want)
			}
		})
	}
}

func TestTickGrowsOpenOfferUnderItsNonce(t *testing.T) {
	bot, client, market := testBot(t)
	market.AvailableCash = big.NewInt(500000)
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	first := client.created[0]
	client.offers = []threef.OfferDto{listed(market, 15, first, "SUBMITTED")}
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 1 {
		t.Fatalf("unchanged capacity re-posted: %+v", client.created)
	}
	market.AvailableCash = big.NewInt(700000)
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 2 || len(client.cancelled) != 0 {
		t.Fatalf("created %d cancelled %d", len(client.created), len(client.cancelled))
	}
	grown := client.created[1]
	if first.Amount != "500000" || grown.Amount != "700000" || grown.ExpectedReturn != "135" || grown.Nonce != first.Nonce || grown.AuctionId != first.AuctionId {
		t.Fatalf("first %+v grown %+v", first, grown)
	}
	// The confirmed update replaced the intent, so the grown row reconciles and nothing is re-posted.
	client.offers = []threef.OfferDto{listed(market, 15, grown, "SUBMITTED")}
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 2 || len(bot.pending) != 1 || bot.pending[0].Update != nil {
		t.Fatalf("created %d pending %+v", len(client.created), bot.pending)
	}
}

func TestTickResizesListedOffers(t *testing.T) {
	// 600000 at the 19000/1e8 floor prices at ceil(114) + margin 2 = 116; the market fits 800001 at 155.
	for _, tc := range []struct {
		name, status, amount, yield, requested string
		want                                   []string // re-posted amount and return
	}{
		{"grows an offer made elsewhere", "SUBMITTED", "600000", "116", "10000000", []string{"800001", "155"}},
		{"lowers a return above the current price", "SUBMITTED", "800001", "158", "10000000", []string{"800001", "155"}},
		{"re-prices terms that no longer fit instead of cancelling", "SUBMITTED", "800001", "200", "10000000", []string{"800001", "155"}},
		// At the bare floor a 599,999 fill would return 113 against a required 114.
		{"adds the partial-fill margin to an offer priced at the floor", "SUBMITTED", "600000", "114", "600000", []string{"600000", "116"}},
		{"keeps an offer at the current terms", "SUBMITTED", "800001", "155", "10000000", nil},
		{"never shrinks to a smaller request", "SUBMITTED", "600000", "116", "500000", nil},
		{"leaves an accepted offer alone", "AWAITING_MINT", "600000", "116", "10000000", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bot, client, market := testBot(t)
			client.auctions[0].AmountRequested = *threef.NewNullableString(&tc.requested)
			row := testOffer(market, 1, tc.status, tc.amount)
			row.ExpectedReturn = tc.yield
			client.offers = []threef.OfferDto{row}
			if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
				t.Fatal(err)
			}
			if len(client.cancelled) != 0 {
				t.Fatalf("cancelled %v", client.cancelled)
			}
			if tc.want == nil {
				if len(client.created) != 0 {
					t.Fatalf("unexpected re-post: %+v", client.created)
				}
				return
			}
			if len(client.created) != 1 || client.created[0].Amount != tc.want[0] || client.created[0].ExpectedReturn != tc.want[1] || client.created[0].Nonce != row.Nonce {
				t.Fatalf("re-posts = %+v, want %v under nonce %s", client.created, tc.want, row.Nonce)
			}
		})
	}
}

func TestTickUnresolvedUpdateKeepsLargerReservationAndRetries(t *testing.T) {
	bot, client, market := testBot(t)
	row := testOffer(market, 1, "SUBMITTED", "600000")
	row.ExpectedReturn = "116"
	client.offers = []threef.OfferDto{row}
	client.createErr = &apiStatusError{status: 500, operation: "create offer"}
	if err := bot.Tick(t.Context(), market, client.auctions); err == nil {
		t.Fatal("missing unresolved update")
	}
	if len(bot.pending) != 1 || bot.pending[0].Update == nil || bot.pending[0].Offer.Amount != "600000" {
		t.Fatalf("pending = %+v", bot.pending)
	}
	live, _, err := inventory(market.Account, client.offers, map[uint64]threef.AuctionDto{1: client.auctions[0]})
	if err != nil {
		t.Fatal(err)
	}
	if cash, pair := reserveOffers(market, live, bot.pending, nil); cash.String() != "800001" || pair.String() != "800001" {
		t.Fatalf("reserved cash %s pair %s, want the re-posted 800001", cash, pair)
	}
	client.createErr = nil
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 2 || !sameOffer(t, client.created[0], client.created[1]) || bot.pending[0].Update != nil || bot.pending[0].Offer.Amount != "800001" {
		t.Fatalf("created %+v pending %+v", client.created, bot.pending[0])
	}
	// Either set of terms reconciles while the outcome was unknown; the listed update is adopted.
	client.offers = []threef.OfferDto{listed(market, 12, client.created[1], "SUBMITTED")}
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 2 {
		t.Fatalf("re-posted a confirmed update: %+v", client.created)
	}
}

// An unresolved increase is not sent again once cash or budget no longer covers it.
func TestTickUnresolvedIncreaseIsNotReplayedPastLimits(t *testing.T) {
	for _, limit := range []string{"cash", "budget"} {
		t.Run(limit, func(t *testing.T) {
			bot, client, market := testBot(t)
			row := testOffer(market, 1, "SUBMITTED", "600000")
			row.ExpectedReturn = "116"
			client.offers = []threef.OfferDto{row}
			client.createErr = &apiStatusError{status: 500, operation: "create offer"}
			if err := bot.Tick(t.Context(), market, client.auctions); err == nil {
				t.Fatal("missing unresolved update")
			}
			client.createErr = nil
			if limit == "cash" {
				market.AvailableCash = big.NewInt(700000)
			} else {
				market.Budget = big.NewInt(700000)
			}
			if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
				t.Fatal(err)
			}
			if len(client.created) != 1 || len(client.cancelled) != 1 {
				t.Fatalf("created %+v cancelled %v; want the 800001 re-post not sent again and the offer withdrawn", client.created, client.cancelled)
			}
		})
	}
}

// An unresolved smaller re-post is sent again: it fits the cash that made it necessary.
func TestTickUnresolvedShrinkIsRetried(t *testing.T) {
	bot, client, market := testBot(t)
	row := testOffer(market, 1, "SUBMITTED", "600000")
	row.ExpectedReturn = "116"
	client.offers = []threef.OfferDto{row}
	market.AvailableCash = big.NewInt(400000)
	client.createErr = &apiStatusError{status: 500, operation: "create offer"}
	if err := bot.Tick(t.Context(), market, client.auctions); err == nil {
		t.Fatal("missing unresolved update")
	}
	client.createErr = nil
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 2 || client.created[0].Amount != "400000" || !sameOffer(t, client.created[0], client.created[1]) || len(client.cancelled) != 0 {
		t.Fatalf("created %+v cancelled %v; want the 400000 re-post sent twice and no withdrawal", client.created, client.cancelled)
	}
}

func TestTickStopsResizingAfterRefusal(t *testing.T) {
	for _, status := range []int{400, 409} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			bot, client, market := testBot(t)
			row := testOffer(market, 1, "SUBMITTED", "600000")
			row.ExpectedReturn = "116"
			client.offers = []threef.OfferDto{row}
			client.createErr = &apiStatusError{status: status, operation: "create offer"}
			if err := bot.Tick(t.Context(), market, client.auctions); err == nil || !strings.Contains(err.Error(), "update rejected") {
				t.Fatalf("err = %v, want update rejected", err)
			}
			client.createErr = nil
			if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
				t.Fatal(err)
			}
			if len(client.created) != 1 || len(client.cancelled) != 0 || bot.pending[0].Update != nil {
				t.Fatalf("created %d cancelled %d pending %+v", len(client.created), len(client.cancelled), bot.pending[0])
			}
		})
	}
}

// A cancelled row leaves its auction open to a new bid whoever cancelled it: this bot, one running
// before a restart, or the curator UI.
func TestTickRebidsAfterACancel(t *testing.T) {
	bot, client, market := testBot(t)
	client.offers = []threef.OfferDto{testOffer(market, 1, "CANCELLED", "950000")}
	if err := bot.Tick(t.Context(), market, client.auctions); err != nil {
		t.Fatal(err)
	}
	if len(client.created) != 1 || len(client.cancelled) != 0 {
		t.Fatalf("created %d cancelled %d, want one new bid", len(client.created), len(client.cancelled))
	}
}
