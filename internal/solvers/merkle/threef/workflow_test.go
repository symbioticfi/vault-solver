package threef

import (
	"bytes"
	"context"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	ethereum "github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/bindings/accessmanager"
	accountbinding "github.com/symbioticfi/merkle-executor/sdk/bindings/merkleaccount"
	executorbinding "github.com/symbioticfi/merkle-executor/sdk/bindings/recipeexecutor"
	"github.com/symbioticfi/merkle-executor/sdk/keeper"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
	"github.com/symbioticfi/vault-solver/api/threef"
	"github.com/symbioticfi/vault-solver/internal/observability/tracetest"
)

type offerPassData struct {
	pin     provider.Snapshot
	recipe  recipes.Recipe
	tree    *recipes.Tree
	markets []mintMarket
	market  offerMarket
}

func offerPassFixture(t *testing.T) (*offerWorkflow, *fakeClient, offerPassData) {
	t.Helper()
	pin, recipe, tree := fixture(t)
	pin.RecipeHash = common.HexToHash("0xcafe")
	markets, err := inspect(pin, recipe, tree)
	if err != nil {
		t.Fatal(err)
	}
	b, client, m := testBot(t)
	m.Account, m.Executor, m.RecipeHash, m.Asset, m.UnderlyingAsset = pin.Account, pin.Executor, pin.RecipeHash, markets[0].Asset, markets[0].UnderlyingAsset
	m.Policy = markets[0].Policy
	m.Budget, m.AvailableCash, m.MinimumYield1e8 = big.NewInt(45), big.NewInt(123), big.NewInt(2_000_000)
	client.auctions = nil
	return &offerWorkflow{bot: b}, client, offerPassData{pin, recipe, tree, markets, m}
}

func eligibilityReads(t *testing.T, pin provider.Snapshot, recipe recipes.Recipe, tree *recipes.Tree, run func(ethereum.CallMsg) error) readFunc {
	t.Helper()
	reads := marketReads(t, pin, recipe, tree, func(context.Context, ethereum.CallMsg, *big.Int) ([]byte, error) {
		t.Fatal("unexpected read")
		return nil, nil
	})
	return func(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
		if msg.To != nil && *msg.To == pin.Account && bytes.Equal(msg.Data[:4], capabilitySchema.Methods["execute"].ID) {
			if err := run(msg); err != nil {
				return nil, err
			}
		}
		return reads(ctx, msg, block)
	}
}

func TestOfferPassRecoveryRechecksNativeMembership(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		t.Run(strconv.FormatBool(allowed), func(t *testing.T) {
			w, client, data := offerPassFixture(t)
			request := common.HexToAddress("0x1000000000000000000000000000000000000001")
			auction := testAuction(data.market, 1, request)
			auction.AdditionalProperties[exactMaxRateKey] = "1000"
			client.createErr = errors.New("HTTP 500")
			if err := w.bot.Tick(t.Context(), data.market, []threef.AuctionDto{auction}); err == nil {
				t.Fatal("missing initial POST failure")
			}
			client.createErr = nil
			checks := 0
			chain := eligibilityReads(t, data.pin, data.recipe, data.tree, func(ethereum.CallMsg) error {
				checks++
				if !allowed {
					return policyRevertError{}
				}
				return nil
			})
			err := w.evaluate(t.Context(), chain, data.pin, data.markets, []threef.AuctionDto{auction}, nil, nil)
			if (err == nil) != allowed || checks != 1 {
				t.Fatalf("recovery membership checks=%d err=%v", checks, err)
			}
			want := 1
			if allowed {
				want = 2
			}
			if len(client.created) != want {
				t.Fatalf("got %d attempts, want %d", len(client.created), want)
			}
		})
	}
}

func TestOfferPassSkipsHistoricalAndForeignFundingAuctions(t *testing.T) {
	w, c, data := offerPassFixture(t)
	pin, recipe, tree, markets, m := data.pin, data.recipe, data.tree, data.markets, data.market
	historical := testAuction(m, 1, common.HexToAddress("0x101"))
	historical.Status = "SUCCEEDED"
	foreign := m
	foreign.Asset = common.HexToAddress("0x999")
	auctions := []threef.AuctionDto{historical, testAuction(foreign, 2, common.HexToAddress("0x102"))}
	calls := 0
	chain := eligibilityReads(t, pin, recipe, tree, func(ethereum.CallMsg) error { calls++; return policyRevertError{} })
	if err := w.evaluate(t.Context(), chain, pin, markets, auctions, c.offers, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 0 || len(c.created) != 0 {
		t.Fatalf("unrelated catalog consumed eligibility work: calls=%d created=%d", calls, len(c.created))
	}
}

// A chain's book is opened under a span that has ended by the time the plan runs: its ineligible
// requests are reported on the pass's span.
func TestBookOpenedUnderAnEndedSpanReportsIneligibleRequests(t *testing.T) {
	w, c, data := offerPassFixture(t)
	auctions := []threef.AuctionDto{testAuction(data.market, 1, common.HexToAddress("0x101"))}
	chain := eligibilityReads(t, data.pin, data.recipe, data.tree, func(ethereum.CallMsg) error { return policyRevertError{} })
	rec := tracetest.Install(t)
	ctx, end := tracer.Start(t.Context(), "threef-merkle.offers.tick")
	opening, opened := tracer.Start(ctx, "threef-merkle.chain.offers.tick")
	book, err := w.open(opening, chain, data.pin, data.markets, auctions, c.offers, nil)
	opened(err)
	if err == nil {
		_, err = runBooks(ctx, book)
	}
	end(err)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range tracetest.Ended(t, rec, "threef-merkle.offers.tick").Events() {
		for _, attribute := range event.Attributes {
			if event.Name == "declined" && attribute.Key == "reason" && strings.Contains(attribute.Value.AsString(), "policy consume") {
				return
			}
		}
	}
	t.Fatal("the pass's span omitted the policy rejection")
}

func TestOfferPassMemoizesNegativeMembershipPerPin(t *testing.T) {
	w, c, data := offerPassFixture(t)
	pin, recipe, tree, markets, m := data.pin, data.recipe, data.tree, data.markets, data.market
	auctions := []threef.AuctionDto{}
	for i := 1; i <= 50; i++ {
		auctions = append(auctions, testAuction(m, float32(i), common.HexToAddress("0x101")))
	}
	calls := 0
	chain := eligibilityReads(t, pin, recipe, tree, func(ethereum.CallMsg) error { calls++; return policyRevertError{} })
	rec := tracetest.Install(t)
	ctx, end := tracer.Start(t.Context(), "threef-merkle.offers.tick")
	err := w.evaluate(ctx, chain, pin, markets, auctions, c.offers, nil)
	end(err)
	if err != nil {
		t.Fatal(err)
	}
	events := tracetest.Ended(t, rec, "threef-merkle.offers.tick").Events()
	found := false
	for _, event := range events {
		for _, attribute := range event.Attributes {
			if event.Name == "declined" && attribute.Key == "reason" && strings.Contains(attribute.Value.AsString(), "policy consume") {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("offer tick omitted policy rejection: %v", events)
	}
	if calls != 1 {
		t.Fatalf("one rejected request simulated %d times at one pin", calls)
	}
	pin.BlockNumber = big.NewInt(11)
	// A later pin must observe membership again, including prior negative results.
	chain = eligibilityReads(t, pin, recipe, tree, func(ethereum.CallMsg) error { calls++; return policyRevertError{} })
	if err := w.evaluate(t.Context(), chain, pin, markets, auctions, c.offers, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("eligibility cache escaped its pin: %d calls", calls)
	}
}

func TestOfferPassMaintainsCommitmentBeforeOptionalAuctionFailure(t *testing.T) {
	w, c, data := offerPassFixture(t)
	pin, recipe, tree, markets, m := data.pin, data.recipe, data.tree, data.markets, data.market
	request := common.HexToAddress("0x1000000000000000000000000000000000000001")
	live := testAuction(m, 1, request)
	live.Status = "SOLVED"
	optional := common.HexToAddress("0x102")
	auctions := []threef.AuctionDto{live, testAuction(m, 2, optional)}
	c.offers = []threef.OfferDto{testOffer(m, 1, "SUBMITTED", "46")}
	optionalCalls := 0
	chain := eligibilityReads(t, pin, recipe, tree, func(msg ethereum.CallMsg) error {
		if bytes.Contains(msg.Data, common.LeftPadBytes(optional.Bytes(), 32)) {
			optionalCalls++
			return errors.New("optional RPC unavailable")
		}
		return nil
	})
	if err := w.evaluate(t.Context(), chain, pin, markets, auctions, c.offers, nil); err != nil {
		t.Fatal(err)
	}
	if len(c.cancelled) != 1 || optionalCalls != 0 {
		t.Fatalf("maintenance starved: cancelled=%v optional calls=%d", c.cancelled, optionalCalls)
	}
}

func TestOfferPassChecksAllUnansweredAuctions(t *testing.T) {
	for _, count := range []int{1, 257} {
		t.Run(fmt.Sprintf("auctions%d", count), func(t *testing.T) {
			w, c, data := offerPassFixture(t)
			auctions := make([]threef.AuctionDto, 0, count)
			for i := 1; i <= count; i++ {
				auctions = append(auctions, testAuction(data.market, float32(i), common.BigToAddress(big.NewInt(int64(100+i)))))
			}
			calls := 0
			chain := eligibilityReads(t, data.pin, data.recipe, data.tree, func(ethereum.CallMsg) error {
				calls++
				return policyRevertError{}
			})
			if err := w.evaluate(t.Context(), chain, data.pin, data.markets, auctions, c.offers, nil); err != nil {
				t.Fatal(err)
			}
			if calls != count {
				t.Fatalf("checked %d of %d unanswered auctions in one pass", calls, count)
			}
		})
	}
}

func TestOfferPassChecksAllCandidatesBeforePosting(t *testing.T) {
	w, c, data := offerPassFixture(t)
	auctions := make([]threef.AuctionDto, 0, 3)
	for i := 1; i <= 3; i++ {
		auction := testAuction(data.market, float32(i), common.BigToAddress(big.NewInt(int64(100+i))))
		auction.AdditionalProperties[exactMaxRateKey] = "10000"
		auctions = append(auctions, auction)
	}
	calls := 0
	chain := eligibilityReads(t, data.pin, data.recipe, data.tree, func(ethereum.CallMsg) error { calls++; return nil })
	c.beforeCreate = func(threef.CreateOfferDto) {
		if calls != 3 {
			t.Fatalf("posted before checking all auctions: %d eligibility checks", calls)
		}
	}
	if err := w.evaluate(t.Context(), chain, data.pin, data.markets, auctions, c.offers, nil); err != nil {
		t.Fatal(err)
	}
	if len(c.created) != 1 || c.created[0].AuctionId != 1 {
		t.Fatalf("unexpected first offer: %+v", c.created)
	}
}

func TestOfferPassChecksAuctionsAnsweredOnlyByAnotherMaker(t *testing.T) {
	w, c, data := offerPassFixture(t)
	request := common.HexToAddress("0x102")
	auctions := []threef.AuctionDto{testAuction(data.market, 2, request)}
	foreign := testOffer(data.market, 2, "SUBMITTED", "1")
	foreign.Maker, foreign.RequestId = common.HexToAddress("0x999").Hex(), request.Hex()
	c.offers = []threef.OfferDto{foreign}
	calls := 0
	chain := eligibilityReads(t, data.pin, data.recipe, data.tree, func(ethereum.CallMsg) error {
		calls++
		return policyRevertError{}
	})
	if err := w.evaluate(t.Context(), chain, data.pin, data.markets, auctions, c.offers, nil); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("unanswered auction affected by another maker's offer: %d checks", calls)
	}
}

func TestOfferPassRechecksSnapshotAfterOptionalEligibility(t *testing.T) {
	w, c, data := offerPassFixture(t)
	auction := testAuction(data.market, 1, common.HexToAddress("0x101"))
	auction.AdditionalProperties[exactMaxRateKey] = "10000"
	chain := eligibilityReads(t, data.pin, data.recipe, data.tree, func(ethereum.CallMsg) error { return nil })
	checks := 0
	changed := errors.New("snapshot changed")
	err := w.evaluate(t.Context(), chain, data.pin, data.markets, []threef.AuctionDto{auction}, c.offers, func(context.Context) error {
		checks++
		if checks > 1 {
			return changed
		}
		return nil
	})
	if !errors.Is(err, changed) || checks != 2 || len(c.created) != 0 || len(c.cancelled) != 0 {
		t.Fatalf("snapshot fence lost: checks=%d err=%v", checks, err)
	}
}

func TestOfferPassMemoizesPositiveMembershipPerPin(t *testing.T) {
	w, c, data := offerPassFixture(t)
	auctions := []threef.AuctionDto{}
	for i := 1; i <= 50; i++ {
		auctions = append(auctions, testAuction(data.market, float32(i), common.HexToAddress("0x101")))
	}
	calls := 0
	chain := eligibilityReads(t, data.pin, data.recipe, data.tree, func(ethereum.CallMsg) error { calls++; return nil })
	validations := 0
	if err := w.evaluate(t.Context(), chain, data.pin, data.markets, auctions, c.offers, func(context.Context) error { validations++; return nil }); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || validations != 2 || len(c.created) != 0 {
		t.Fatalf("positive membership/stage repeated or floor bypassed: calls=%d validations=%d created=%d", calls, validations, len(c.created))
	}
}

type offerTestChain struct {
	readFunc

	header   *types.Header
	logs     []types.Log
	headerFn func(*big.Int) (*types.Header, error)
}

func (c offerTestChain) HeaderByHash(context.Context, common.Hash) (*types.Header, error) {
	return c.header, nil
}
func (c offerTestChain) HeaderByNumber(_ context.Context, block *big.Int) (*types.Header, error) {
	if c.headerFn != nil {
		return c.headerFn(block)
	}
	return c.header, nil
}
func (c offerTestChain) FilterLogs(context.Context, ethereum.FilterQuery) ([]types.Log, error) {
	return c.logs, nil
}

func TestOfferTickAuthenticatesWithoutPermissionServiceOrMint(t *testing.T) {
	for _, change := range []string{"valid", "recipe cap", "recipe cap without tree", "account", "caller", "recipe", "recipe block", "root", "role", "role before POST", "role before cancel", "role read failure", "manager allowed", "manager denied", "manager delayed", "manager inconsistent grant", "manager revoked before POST", "manager revoked before cancel", "manager read failure", "manager malformed response"} {
		t.Run(change, func(t *testing.T) {
			w, client, data := offerPassFixture(t)
			pin, recipe, market := data.pin, data.recipe, data.markets[0]
			wantAmount := "45"
			switch change {
			case "recipe cap":
				for _, step := range recipe.Steps {
					if literalUpperBound(step) != nil && step[5] == recipes.Input &&
						new(big.Int).SetBytes(step[6:33]).Cmp(market.Principal.Value) == 0 {
						big.NewInt(30).FillBytes(step[38:65])
					}
				}
				w.tree = data.tree
				wantAmount = "30"
			case "recipe cap without tree":
				wantAmount = ""
			default:
				maximum := mintPrincipalCeiling()
				for _, step := range recipe.Steps {
					bound := literalUpperBound(step)
					if bound != nil && (step[5] == recipes.Input || step[5] == recipes.Result) && bound.Cmp(maximum) < 0 {
						maximum.FillBytes(step[38:65])
					}
				}
			}
			pin.Caller = common.HexToAddress("0xcafe")
			sender := pin.Caller
			forwarded := strings.HasPrefix(change, "manager ")
			if forwarded {
				sender = common.HexToAddress("0x5eade7")
			}
			original := &types.Header{Number: pin.BlockNumber, Time: pin.Timestamp, Difficulty: new(big.Int)}
			fresh := types.CopyHeader(original)
			fresh.Number = new(big.Int).Add(original.Number, big.NewInt(1))
			executor := executorbinding.NewRecipeExecutor().GetABI()
			account := accountbinding.NewMerkleAccount().GetABI()
			hash, err := recipes.HashRecipe(recipe)
			if err != nil {
				t.Fatal(err)
			}
			event := executor.Events["SetRecipe"]
			encoded, err := event.Inputs.NonIndexed().Pack(recipe.Queries, recipe.Steps)
			if err != nil {
				t.Fatal(err)
			}
			log := types.Log{Address: pin.Executor, BlockNumber: pin.BlockNumber.Uint64(), BlockHash: original.Hash(), Topics: []common.Hash{event.ID, hash}, Data: encoded}
			manager, collateral := common.HexToAddress("0x91"), common.HexToAddress("0x92")
			auction := testAuction(data.market, 1, common.HexToAddress("0x101"))
			auction.Asset.Set(&threef.ResolvedAssetDto{PositionManager: manager.Hex()})
			auction.AdditionalProperties[exactMaxRateKey] = "10000"
			client.auctions = []threef.AuctionDto{auction}
			if change == "role before cancel" || change == "manager revoked before cancel" {
				row := testOffer(data.market, 1, "SUBMITTED", "100")
				row.RequestId = auction.RequestId
				client.offers = []threef.OfferDto{row}
			}
			base := eligibilityReads(t, pin, recipe, data.tree, func(ethereum.CallMsg) error { return nil })
			chain := offerTestChain{logs: []types.Log{log}}
			heads, roleReads, managerReads := 0, 0, 0
			chain.headerFn = func(block *big.Int) (*types.Header, error) {
				if block == nil {
					heads++
					if heads == 1 {
						return original, nil
					}
					return fresh, nil
				}
				header := original
				if block.Cmp(fresh.Number) == 0 {
					header = fresh
				}
				return header, nil
			}
			chain.readFunc = func(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
				switch *msg.To {
				case pin.Caller:
					managerReads++
					manager := accessmanager.NewAccessManager()
					expected := manager.PackCanCall(sender, pin.Executor, [4]byte(executor.Methods["execute"].ID))
					if !forwarded || !bytes.Equal(msg.Data, expected) || block.Cmp(fresh.Number) != 0 {
						t.Fatal("incorrect AccessManager authorization identity, selector or fresh block")
					}
					if change == "manager read failure" {
						return nil, errors.New("manager unavailable")
					}
					if change == "manager malformed response" {
						return []byte{1}, nil
					}
					allowed, delay := true, uint32(0)
					switch change {
					case "manager denied":
						allowed = false
					case "manager delayed":
						allowed, delay = false, 60
					case "manager inconsistent grant":
						delay = 60
					case "manager revoked before POST":
						allowed = heads < 3
					case "manager revoked before cancel":
						allowed = heads < 2
					}
					return manager.GetABI().Methods["canCall"].Outputs.Pack(allowed, delay)
				case pin.Executor:
					method, err := executor.MethodById(msg.Data)
					if err != nil {
						return nil, err
					}
					modified := block.Cmp(fresh.Number) == 0
					switch method.Name {
					case "account", "caller":
						value := pin.Account
						if method.Name == "caller" {
							value = pin.Caller
						}
						if modified && change == method.Name {
							value = common.HexToAddress("0xbad")
						}
						return method.Outputs.Pack(value)
					case "recipeHash":
						value := hash
						if modified && change == "recipe" {
							value = common.HexToHash("0xbad")
						}
						return method.Outputs.Pack(value)
					case "recipeBlock":
						value := pin.BlockNumber
						if modified && change == "recipe block" {
							value = fresh.Number
						}
						return method.Outputs.Pack(value)
					default:
						t.Fatal("offer authorization attempted mint execution")
					}
				case pin.Account:
					if method, err := account.MethodById(msg.Data); err == nil {
						switch method.Name {
						case "root":
							value := pin.Root
							if block.Cmp(fresh.Number) == 0 && change == "root" {
								value = common.HexToHash("0xbad")
							}
							return method.Outputs.Pack(value)
						case "hasRole":
							roleReads++
							if block.Cmp(fresh.Number) != 0 {
								t.Fatal("offer leaf roles lost fresh block pin")
							}
							if change == "role read failure" {
								return nil, errors.New("role unavailable")
							}
							allowed := true
							switch change {
							case "role":
								allowed = false
							case "role before POST":
								allowed = heads < 3
							case "role before cancel":
								allowed = heads < 2
							}
							return method.Outputs.Pack(allowed)
						}
					}
				case manager:
					return positionManagerABI.GetABI().Methods["assets"].Outputs.Pack(collateral, common.Address{})
				case collateral:
					return underlyingAssetABI.GetABI().Methods["underlying"].Outputs.Pack(market.UnderlyingAsset)
				}
				return base(ctx, msg, block)
			}
			// Only the cap case has a cached permission tree. No case needs a mint authorization.
			w.planner = &keeper.Planner{Chain: chain, ChainID: pin.ChainID, Caller: pin.Caller, Sender: sender}
			w.strategy.Config.Executor, w.strategy.Config.Account = pin.Executor.Hex(), pin.Account.Hex()
			w.policy, w.api = market.Policy, client
			err = w.Tick(t.Context())
			if change == "recipe cap without tree" {
				if err != nil || len(client.created) != 0 || len(client.cancelled) != 0 {
					t.Fatalf("unknown recipe cap changed offers: creates=%v cancels=%v err=%v", client.created, client.cancelled, err)
				}
				return
			}
			if change == "valid" || change == "recipe cap" || change == "manager allowed" {
				if err != nil || len(client.created) != 1 || client.created[0].Amount != wantAmount {
					t.Fatalf("policy capacity was not offered: %+v, err=%v", client.created, err)
				}
				inspection, err := recipes.Inspect(recipe)
				if err != nil {
					t.Fatal(err)
				}
				leaves := 0
				for _, slot := range inspection.Slots {
					leaves += len(slot.Leaves)
				}
				if forwarded && managerReads != 2 || !forwarded && managerReads != 0 {
					t.Fatalf("authorization was not checked before each offer mutation: reads=%d", managerReads)
				}
				if roleReads != 2*leaves {
					t.Fatalf("all recipe leaves must be authorized before every mutation: reads=%d, leaves=%d", roleReads, leaves)
				}
			} else if err == nil || len(client.created) != 0 || len(client.cancelled) != 0 {
				t.Fatalf("changed authorization caused side effects: created=%v cancelled=%v err=%v", client.created, client.cancelled, err)
			}
		})
	}
}

// The fixture recipe tops the account up from two committed sources before it mints, so an offer may
// promise the cash plus what both can pay. An unreadable source falls back to the cash.
func TestOfferSizingCountsRecipeFundingSources(t *testing.T) {
	for _, tc := range []struct {
		name      string
		sourceErr error
		want      string
	}{
		{"cash plus what both sources can pay", nil, "70000"},
		{"an unreadable source falls back to cash", errors.New("rpc down"), "10000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, data := offerPassFixture(t)
			w.recipe = data.recipe
			market := data.markets[0]
			auction := testAuction(data.market, 1, common.HexToAddress("0x1000000000000000000000000000000000000001"))
			auction.AdditionalProperties[exactMaxRateKey] = "1000"
			base := eligibilityReads(t, data.pin, data.recipe, data.tree, func(ethereum.CallMsg) error { return nil })
			sourceReads := 0
			chain := readFunc(func(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
				switch {
				case msg.From == data.pin.Executor:
					sourceReads++
					return common.BigToHash(big.NewInt(30000)).Bytes(), tc.sourceErr
				case *msg.To == market.Asset:
					return tokenABI.GetABI().Methods["balanceOf"].Outputs.Pack(big.NewInt(10000))
				case *msg.To == market.Policy && bytes.HasPrefix(msg.Data, policySchema.Methods["remainingAssets"].ID):
					return policySchema.Methods["remainingAssets"].Outputs.Pack(big.NewInt(1_000_000))
				}
				return base(ctx, msg, block)
			})
			if err := w.evaluate(t.Context(), chain, data.pin, data.markets, []threef.AuctionDto{auction}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if sourceReads == 0 {
				t.Fatal("the recipe's funding source was never read")
			}
			if len(client.created) != 1 || client.created[0].Amount != tc.want {
				t.Fatalf("offers = %+v, want one of %s", client.created, tc.want)
			}
		})
	}
}

func TestMatchMintMarketsUsesExecutableGroupCaps(t *testing.T) {
	asset, underlying := common.HexToAddress("0xaa"), common.HexToAddress("0xbb")
	market := mintMarket{Asset: asset, UnderlyingAsset: underlying}
	exact := mintMarket{Asset: asset, UnderlyingAsset: underlying, MaxPrincipal: big.NewInt(40)}
	dynamic := mintMarket{Asset: asset, MaxPrincipal: big.NewInt(30)}
	uncapped := mintMarket{Asset: asset}
	other := mintMarket{Asset: asset, UnderlyingAsset: common.HexToAddress("0xcc"), MaxPrincipal: big.NewInt(80)}
	for _, tc := range []struct {
		name   string
		groups []mintMarket
		want   string
	}{
		{"different pair", []mintMarket{other}, "unsupported"},
		{"dynamic pair", []mintMarket{dynamic, other}, "30"},
		{"largest usable cap", []mintMarket{dynamic, exact, other}, "40"},
		{"uncapped usable group", []mintMarket{exact, uncapped}, "uncapped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			matched := matchMintMarkets([]mintMarket{market}, tc.groups)
			if len(matched) != 1 {
				t.Fatalf("matched %d markets, want the pair kept", len(matched))
			}
			got := "unsupported"
			if !matched[0].Unserved {
				got = "uncapped"
				if matched[0].MaxPrincipal != nil {
					got = matched[0].MaxPrincipal.String()
				}
			}
			if got != tc.want {
				t.Fatalf("market cap = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestOfferSizingHonorsCommittedMintCap(t *testing.T) {
	for _, tc := range []struct {
		reserved string
		want     string
	}{
		{"", "40000"},
		{"15000", "25000"},
		{"40000", ""},
	} {
		t.Run("reserved="+tc.reserved, func(t *testing.T) {
			w, client, data := offerPassFixture(t)
			data.markets[0].MaxPrincipal = big.NewInt(40000)
			request := common.HexToAddress("0x1000000000000000000000000000000000000001")
			auctions := []threef.AuctionDto{testAuction(data.market, 1, request)}
			auctions[0].AdditionalProperties[exactMaxRateKey] = "1000"
			if tc.reserved != "" {
				auctions = append(auctions, testAuction(data.market, 2, request))
				client.offers = []threef.OfferDto{testOffer(data.market, 2, "AWAITING_MINT", tc.reserved)}
			}
			base := eligibilityReads(t, data.pin, data.recipe, data.tree, func(ethereum.CallMsg) error { return nil })
			chain := readFunc(func(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
				switch {
				case *msg.To == data.market.Asset:
					return word(100000), nil
				case *msg.To == data.market.Policy && bytes.HasPrefix(msg.Data, policySchema.Methods["remainingAssets"].ID):
					return word(100000), nil
				}
				return base(ctx, msg, block)
			})
			if err := w.evaluate(t.Context(), chain, data.pin, data.markets, auctions, client.offers, nil); err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if len(client.created) != 0 {
					t.Fatalf("unexpected offer after the cap was reached: %+v", client.created)
				}
			} else if len(client.created) != 1 || client.created[0].Amount != tc.want {
				t.Fatalf("offers = %+v, want one for %s", client.created, tc.want)
			}
		})
	}
}

// lensChain is a pinned reader whose RPC also runs the SDK's prefix lens.
type lensChain struct {
	readFunc

	lens func() ([]byte, error)
}

func (c lensChain) CallContractWithCode(context.Context, ethereum.CallMsg, *big.Int, []byte) ([]byte, error) {
	return c.lens()
}

// With the permission tree at hand the pass replays the recipe's funding steps and sizes on the
// balance that leaves, not on the sum of the limits. A replay that fails steps down to that sum.
func TestOfferSizingReplaysFundingSteps(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lensErr error
		want    string
	}{
		{"the replayed balance sizes the offer", nil, "25000"},
		{"a failed replay falls back to the limits", errors.New("execution reverted"), "40000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, client, data := offerPassFixture(t)
			market := data.markets[0]
			leaf := recipes.Leaf{Target: common.HexToAddress("0xfeed"), Value: new(big.Int), Data: make([]byte, 68), DataMask: append(make([]byte, 36), bytes.Repeat([]byte{0xff}, 32)...)}
			var err error
			if leaf.Hash, err = recipes.HashLeaf(leaf); err != nil {
				t.Fatal(err)
			}
			pack := func(arguments abi.Arguments, values ...any) []byte {
				packed, err := arguments.Pack(values...)
				if err != nil {
					t.Fatal(err)
				}
				return packed
			}
			operand := func(source uint8, value int64) *big.Int {
				return new(big.Int).Or(new(big.Int).Lsh(big.NewInt(int64(source)), 216), big.NewInt(value))
			}
			query, pair := recipes.Arguments("address", "bytes", "uint256[]", "uint256"), recipes.Arguments("uint256", "uint256")
			amount := operand(recipes.Result, 3)
			// One source: withdraw min(principal less the live balance, what the venue can pay).
			w.recipe = recipes.Recipe{
				Queries: [][]byte{
					pack(query, market.Asset, tokenABI.PackBalanceOf(data.pin.Account), []*big.Int{}, new(big.Int)),
					pack(query, leaf.Target, make([]byte, 36), []*big.Int{}, new(big.Int)),
				},
				Steps: [][]byte{
					append([]byte{recipes.Read}, common.BigToHash(big.NewInt(0)).Bytes()...),
					append([]byte{recipes.SaturatingSub}, pack(pair, operand(recipes.Input, 1), operand(recipes.Result, 0))...),
					append([]byte{recipes.Read}, common.BigToHash(big.NewInt(1)).Bytes()...),
					append([]byte{recipes.Min}, pack(pair, operand(recipes.Result, 1), operand(recipes.Result, 2))...),
					append([]byte{recipes.Manage}, pack(recipes.Arguments("uint256", "bytes32[]", "uint256[][]"), amount, [][32]byte{leaf.Hash}, [][]*big.Int{{new(big.Int).Or(new(big.Int).Lsh(big.NewInt(36), 224), amount)}})...),
				},
			}
			w.tree = &recipes.Tree{Root: leaf.Hash, Leaves: []recipes.Leaf{leaf}}
			w.snapshot = recipes.Snapshot{BlockNumber: data.pin.BlockNumber.Uint64(), Executor: data.pin.Executor, Account: data.pin.Account, Caller: common.HexToAddress("0xca11"), Root: leaf.Hash}
			auction := testAuction(data.market, 1, common.HexToAddress("0x1000000000000000000000000000000000000001"))
			auction.AdditionalProperties[exactMaxRateKey] = "1000"
			base := eligibilityReads(t, data.pin, data.recipe, data.tree, func(ethereum.CallMsg) error { return nil })
			chain := lensChain{
				readFunc: func(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
					switch {
					case msg.From == data.pin.Executor:
						return common.BigToHash(big.NewInt(30000)).Bytes(), nil
					case *msg.To == market.Asset:
						return tokenABI.GetABI().Methods["balanceOf"].Outputs.Pack(big.NewInt(10000))
					case *msg.To == market.Policy && bytes.HasPrefix(msg.Data, policySchema.Methods["remainingAssets"].ID):
						return policySchema.Methods["remainingAssets"].Outputs.Pack(big.NewInt(1_000_000))
					}
					return base(ctx, msg, block)
				},
				lens: func() ([]byte, error) {
					// Five steps and the appended balance read, which is the answer.
					values := []*big.Int{new(big.Int), new(big.Int), new(big.Int), new(big.Int), new(big.Int), big.NewInt(25000)}
					return pack(recipes.Arguments("uint256[]"), values), tc.lensErr
				},
			}
			if err := w.evaluate(t.Context(), chain, data.pin, data.markets, []threef.AuctionDto{auction}, nil, nil); err != nil {
				t.Fatal(err)
			}
			if len(client.created) != 1 || client.created[0].Amount != tc.want {
				t.Fatalf("offers = %+v, want one of %s", client.created, tc.want)
			}
		})
	}
}

// A workflow sharing cash with other chains sizes on the ledger's figure, checks eligibility its
// own way, and neither bids nor withdraws for a market whose cash is unknown.
func TestOfferPassUsesSharedCashAndOwnEligibility(t *testing.T) {
	request := common.HexToAddress("0x1000000000000000000000000000000000000001")
	chainFor := func(data offerPassData) readFunc {
		return func(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
			market := data.markets[0]
			switch {
			case *msg.To == market.Asset:
				return tokenABI.GetABI().Methods["balanceOf"].Outputs.Pack(big.NewInt(10000))
			case *msg.To == market.Policy && bytes.HasPrefix(msg.Data, policySchema.Methods["remainingAssets"].ID):
				return policySchema.Methods["remainingAssets"].Outputs.Pack(big.NewInt(1_000_000))
			case *msg.To == data.pin.Account:
				t.Fatal("the Ethereum capability check ran although the workflow has its own")
			}
			return marketReads(t, data.pin, data.recipe, data.tree, nil)(ctx, msg, block)
		}
	}
	t.Run("the ledger's figure sizes the offer", func(t *testing.T) {
		w, client, data := offerPassFixture(t)
		checked := 0
		w.eligible = func(_ context.Context, _ provider.Reader, _ provider.Snapshot, _ mintMarket, got common.Address, _ *big.Int) error {
			checked++
			if got != request {
				t.Fatalf("eligibility asked for %s", got.Hex())
			}
			return nil
		}
		w.cash = func(market mintMarket, fundable *big.Int) (*big.Int, error) {
			if market.Asset != data.markets[0].Asset || fundable.Int64() != 10000 {
				t.Fatalf("cash asked for %s with fundable %s", market.Asset.Hex(), fundable)
			}
			return big.NewInt(6000), nil
		}
		auction := testAuction(data.market, 1, request)
		auction.AdditionalProperties[exactMaxRateKey] = "1000"
		if err := w.evaluate(t.Context(), chainFor(data), data.pin, data.markets, []threef.AuctionDto{auction}, nil, nil); err != nil {
			t.Fatal(err)
		}
		if checked == 0 || len(client.created) != 1 || client.created[0].Amount != "6000" || !w.changed {
			t.Fatalf("checked %d, offers %+v, changed %t; want one offer of 6000", checked, client.created, w.changed)
		}
	})
	t.Run("an earlier auction is bid on with cash an offer on another chain holds", func(t *testing.T) {
		w, client, data := offerPassFixture(t)
		w.eligible = func(context.Context, provider.Reader, provider.Snapshot, mintMarket, common.Address, *big.Int) error {
			return nil
		}
		// The account's 10000 is all held by an offer on another chain whose auction solves in 6h.
		bot, remoteClient, remoteMarket := solveOrderFixture(t, auctionSpec{"10000", "6h"})
		remoteMarket.ChainID, remoteMarket.Policy, remoteMarket.Asset = 8453, common.HexToAddress("0x51"), common.HexToAddress("0x8335")
		deposit := threef.AuctionDepositAssetDto{Address: strings.ToLower(remoteMarket.Asset.Hex())}
		remoteClient.auctions[0].DepositAsset = *threef.NewNullableAuctionDepositAssetDto(&deposit)
		remoteClient.hold(remoteMarket, 1, "10000")
		token := data.markets[0].Asset
		reserved := map[common.Address]*big.Int{token: new(big.Int)}
		chain := chainCash{token: token, asset: remoteMarket.Asset, cash: remoteCash{Manager: new(big.Int), Transit: new(big.Int), Committed: big.NewInt(10000)}, fundable: big.NewInt(10000)}
		var remote []cashHook
		w.cash, remote = sharedCash(reserved, []chainCash{chain})
		w.held = func(asset common.Address) *big.Int { return reserved[asset] }
		remoteMarket.LiveCash = func() *big.Int {
			cash, _ := remote[0](mintMarket{Asset: remoteMarket.Asset}, new(big.Int))
			return cash
		}
		auction := testAuction(data.market, 1, request)
		auction.AdditionalProperties[exactMaxRateKey] = "1000"
		requested, start := "4000", w.bot.Now().Add(30*time.Minute).UTC().Format(time.RFC3339)
		auction.AmountRequested, auction.SolveStartTime = *threef.NewNullableString(&requested), *threef.NewNullableString(&start)
		book, err := w.open(t.Context(), chainFor(data), data.pin, data.markets, []threef.AuctionDto{auction}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		other := &openBook{offerBook: offerBook{bot: bot, account: remoteMarket.Account, chainID: remoteMarket.ChainID, markets: []offerMarket{remoteMarket}, auctions: remoteClient.auctions, offers: remoteClient.offers,
			held: func(common.Address) *big.Int { return chain.cash.Committed }}, candidates: func(context.Context) error { return nil }, close: func(context.Context) {}}
		if _, err := runBooks(t.Context(), book, other); err != nil {
			t.Fatal(err)
		}
		if len(client.created) != 1 || client.created[0].Amount != "4000" || len(remoteClient.created) != 1 || remoteClient.created[0].Amount != "6000" {
			t.Fatalf("bid %+v, other chain re-posted %+v; want a bid of 4000 and the later offer cut to 6000", client.created, remoteClient.created)
		}
	})
	t.Run("unknown cash leaves the market untouched", func(t *testing.T) {
		w, client, data := offerPassFixture(t)
		w.eligible = func(context.Context, provider.Reader, provider.Snapshot, mintMarket, common.Address, *big.Int) error {
			return nil
		}
		w.cash = func(mintMarket, *big.Int) (*big.Int, error) {
			return nil, errors.Errorf("%w: the other chain could not be read", errCashUnknown)
		}
		// An open offer far above the account's 10000: on a known figure it would be withdrawn.
		held := testOffer(data.market, 1, "SUBMITTED", "900000")
		held.RequestId = request.Hex()
		client.offers = []threef.OfferDto{held}
		auctions := []threef.AuctionDto{testAuction(data.market, 1, request), testAuction(data.market, 2, common.HexToAddress("0x2000000000000000000000000000000000000002"))}
		if err := w.evaluate(t.Context(), chainFor(data), data.pin, data.markets, auctions, client.offers, nil); err != nil {
			t.Fatal(err)
		}
		if len(client.created) != 0 || len(client.cancelled) != 0 || w.changed {
			t.Fatalf("created %+v cancelled %+v changed %t; want nothing touched", client.created, client.cancelled, w.changed)
		}
	})
}

// A pair the committed recipe no longer mints keeps no offers: an accepted one could not be minted.
func TestOfferPassWithdrawsOffersOnUnservedPair(t *testing.T) {
	w, client, data := offerPassFixture(t)
	request := common.HexToAddress("0x1000000000000000000000000000000000000001")
	held := testOffer(data.market, 1, "SUBMITTED", "100")
	held.RequestId = request.Hex()
	client.offers = []threef.OfferDto{held}
	market := data.markets[0]
	market.Unserved, market.Requests = true, map[common.Address]bool{request: true}
	auctions := []threef.AuctionDto{testAuction(data.market, 1, request), testAuction(data.market, 2, common.HexToAddress("0x2000000000000000000000000000000000000002"))}
	noReads := readFunc(func(context.Context, ethereum.CallMsg, *big.Int) ([]byte, error) {
		t.Fatal("an unserved pair needs no policy or funding reads")
		return nil, nil
	})
	if err := w.evaluate(t.Context(), noReads, data.pin, []mintMarket{market}, auctions, client.offers, nil); err != nil {
		t.Fatal(err)
	}
	if len(client.cancelled) != 1 || client.cancelled[0] != 12 || len(client.created) != 0 {
		t.Fatalf("cancelled %v created %+v; want the offer withdrawn and nothing bid", client.cancelled, client.created)
	}
}
