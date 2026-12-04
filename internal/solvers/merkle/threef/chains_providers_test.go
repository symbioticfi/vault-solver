package threef

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/symbioticfi/merkle-executor/sdk/keeper"
	"github.com/symbioticfi/merkle-executor/sdk/provider"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"

	"github.com/symbioticfi/vault-solver/api/bindings/opstack/portal"
	"github.com/symbioticfi/vault-solver/api/threef"
	"github.com/symbioticfi/vault-solver/internal/txmanager"
)

var providerNow = time.Unix(1_900_000_000, 0)

// providerChain is a remote chain with one won request, as the chain providers read it.
type providerChain struct {
	offers   *chainOffers
	ethereum fakeEthereum
	remote   *fakeChain
	client   *fakeClient
	request  common.Address

	balance, principal, yield int64
	mintErr                   error
}

func newProviderChain(t *testing.T, account, manager, policy, asset, token, messenger common.Address) *providerChain {
	t.Helper()
	f := &providerChain{
		ethereum: fakeEthereum{&fakeChain{t: t, block: big.NewInt(200)}, &fakeLogs{}},
		remote:   &fakeChain{t: t, block: big.NewInt(9000)},
		client:   &fakeClient{},
		request:  common.HexToAddress("0x1000000000000000000000000000000000000001"),
		balance:  700, principal: 500, yield: 9,
	}
	deadline := providerNow.Add(2 * time.Hour).Format(time.RFC3339)
	f.client.offers = []threef.OfferDto{{Maker: manager.Hex(), Status: "AWAITING_MINT", ExecutionMode: "PUSH", RequestId: f.request.Hex(), MintDeadline: *threef.NewNullableString(&deadline)}}
	f.remote.on(f.request, requestABI.PackAsset(), func(ethereum.CallMsg) ([]byte, error) { return addressWord(asset), nil })
	f.remote.on(asset, tokenABI.PackBalanceOf(manager), func(ethereum.CallMsg) ([]byte, error) { return word(uint64(f.balance)), nil })
	f.remote.on(f.request, requestABI.PackMintAuthorization(manager), func(ethereum.CallMsg) ([]byte, error) {
		return append(word(uint64(f.principal)), word(uint64(f.yield))...), nil
	})
	f.remote.on(manager, accessManagerBinding.GetABI().Methods["multicall"].ID, func(msg ethereum.CallMsg) ([]byte, error) {
		if msg.From != l2Alias(account) {
			t.Errorf("mint simulated from %s, want the account's alias", msg.From.Hex())
		}
		return nil, f.mintErr
	})
	remote := &remoteChain{
		id: 8453, account: account, manager: manager, asset: asset, tokenMessenger: messenger, transmitter: runtimeTransmitter,
		ethereum: f.ethereum, client: f.remote, attestations: &fakeAttestations{}, transit: newTransit(manager, 0, 6), scanWindow: time.Hour,
		relayer: newRelayer(runtimeTransmitter, func(context.Context, txmanager.Request) txmanager.Result { return txmanager.Result{} }, nil),
	}
	f.offers = &chainOffers{remote: remote, workflow: &offerWorkflow{bot: &offerBot{Client: f.client}, policy: policy}, token: token}
	return f
}

func loadFundRecipe(t *testing.T) (baseRecipeFixture, recipes.Recipe, *recipes.Tree) {
	t.Helper()
	raw, err := os.ReadFile("testdata/base_recipe_fund.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture baseRecipeFixture
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	recipe, err := recipes.DecodeRecipe(fixture.Recipe)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := recipes.DecodeTree(raw)
	if err != nil {
		t.Fatal(err)
	}
	return fixture, recipe, tree
}

func TestChainMintProvider(t *testing.T) {
	fixture, recipe, tree := loadBaseRecipe(t)
	snapshot := provider.Snapshot{BlockNumber: big.NewInt(200), Account: fixture.Account, Executor: common.HexToAddress("0x10")}
	// A portal deposit from the account's alias to the manager, as the mint recipe sends it.
	header := make([]byte, 73)
	binary.BigEndian.PutUint64(header[64:72], baseRecipePortalGas)
	event := portalBinding.GetABI().Events[portal.OptimismPortalTransactionDepositedEventName]
	data, err := event.Inputs.NonIndexed().Pack(slices.Concat(header, []byte{0xca, 0x11}))
	if err != nil {
		t.Fatal(err)
	}
	deposit := types.Log{BlockNumber: 190, BlockHash: common.HexToHash("0x0b"), Index: 4, Data: data,
		Topics: []common.Hash{event.ID, addressTopic(l2Alias(fixture.Account)), addressTopic(fixture.Manager), {}}}

	for _, tc := range []struct {
		name   string
		change func(*providerChain)
		want   string // "" mints
	}{
		{"a won request the manager can pay for", func(*providerChain) {}, ""},
		{"the bridge has not arrived", func(f *providerChain) { f.balance = 499 }, "the manager holds 499 of the 500 authorized"},
		{"a mint is already on its way", func(f *providerChain) {
			f.ethereum.logs = []types.Log{deposit}
			f.remote.fakeReceipts = fakeReceipts{}
			for _, sent := range mustDeposits(t, f, fixture) {
				f.remote.fakeReceipts[sent.L2Hash] = ethereum.NotFound
			}
		}, "has not landed yet"},
		{"the mint would fail on the chain", func(f *providerChain) { f.mintErr = errors.New("execution reverted: budget") }, "the mint fails on chain 8453"},
		{"above the recipe's maximum", func(f *providerChain) { f.principal, f.balance = 20_000_001, 30_000_000 }, "exceeds the recipe's maximum 20000000"},
		{"too close to the deadline", func(f *providerChain) {
			soon := providerNow.Add(20 * time.Second).Format(time.RFC3339)
			f.client.offers[0].MintDeadline = *threef.NewNullableString(&soon)
		}, "is within 30s"},
		{"nothing authorized", func(f *providerChain) { f.principal = 0 }, "no won request with a live authorization"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProviderChain(t, fixture.Account, fixture.Manager, fixture.Policy, baseRecipeUSDC, common.HexToAddress("0xa0b8"), runtimeMessenger)
			tc.change(f)
			p := &chainMintProvider{chain: f.offers, scanWindow: 3 * time.Hour, now: func() time.Time { return providerNow }}
			outputs, err := p.PrepareRecipe(t.Context(), snapshot, recipe, tree, nil)
			if tc.want != "" {
				if !errors.Is(err, provider.ErrNotReady) || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want not ready naming %q", err, tc.want)
				}
				return
			}
			if err != nil || len(outputs) != 1 {
				t.Fatalf("outputs %+v err %v", outputs, err)
			}
			want := map[uint]string{0: new(big.Int).SetBytes(f.request.Bytes()).String(), 1: "500", 2: "9"}
			for index, value := range want {
				if outputs[0].Inputs[index] != value {
					t.Fatalf("input %d = %s, want %s", index, outputs[0].Inputs[index], value)
				}
			}
		})
	}
}

// mustDeposits decodes the deposits the fake Ethereum lists, to learn their hashes on the chain.
func mustDeposits(t *testing.T, f *providerChain, fixture baseRecipeFixture) []portalDeposit {
	t.Helper()
	deposits, err := scanDeposits(t.Context(), f.ethereum, baseRecipePortal, l2Alias(fixture.Account), fixture.Manager, 0, 200)
	if err != nil || len(deposits) != 1 {
		t.Fatalf("deposits %+v err %v", deposits, err)
	}
	return deposits
}

type fundingRecipeChain struct {
	offerTestChain

	runtime fakeEthereum
	account common.Address
}

func (c fundingRecipeChain) CallContract(ctx context.Context, msg ethereum.CallMsg, block *big.Int) ([]byte, error) {
	if *msg.To == c.account || *msg.To == c.logs[0].Address {
		return c.offerTestChain.CallContract(ctx, msg, block)
	}
	return c.runtime.CallContract(ctx, msg, block)
}

func (c fundingRecipeChain) FilterLogs(ctx context.Context, query ethereum.FilterQuery) ([]types.Log, error) {
	if slices.Contains(query.Addresses, c.logs[0].Address) {
		return c.offerTestChain.FilterLogs(ctx, query)
	}
	return c.runtime.FilterLogs(ctx, query)
}

func TestFundProvider(t *testing.T) {
	fixture, recipe, tree := loadFundRecipe(t)
	usdc, messenger := common.HexToAddress("0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48"), common.HexToAddress("0x28b5a0e9C621a5BadaA536219b3a228C8168cf5d")
	executor, mintExecutor, caller := common.HexToAddress("0x10"), common.HexToAddress("0x11"), common.HexToAddress("0x12")
	mint, mintRecipe, mintTree := loadBaseRecipe(t)
	published := recipeTestChain(t, mintExecutor, caller, fixture.Account, mint.RecipeHash, mintRecipe, mintTree, nil)
	snapshot := provider.Snapshot{BlockNumber: published.header.Number, Account: fixture.Account, Executor: executor, Caller: caller}
	market := testMarket()
	market.Account, market.Asset = fixture.Account, usdc
	ethereumRequest := common.HexToAddress("0x2000000000000000000000000000000000000002")

	for _, tc := range []struct {
		name     string
		change   func(*providerChain, *fakeClient)
		want     int64  // amount bridged; 0 expects wantErr
		wantErr  string // not ready, or a hard error when hard is set
		hard     bool
		wantMiss bool
	}{
		// The request needs 500; 100 is there. Ethereum holds 1000.
		{"bridges what the won request lacks", func(f *providerChain, _ *fakeClient) { f.balance = 100 }, 400, "", false, false},
		{"what is there already covers it", func(*providerChain, *fakeClient) {}, 0, "needs 500 for its won requests and has 700 there", false, false},
		{"an oversized authorization is not fundable", func(f *providerChain, _ *fakeClient) {
			f.balance, f.principal = 0, 20_000_001
		}, 0, "needs 0 for its won requests", false, false},
		{"the exact mint cap can be funded", func(f *providerChain, _ *fakeClient) {
			f.balance, f.principal = 19_999_900, 20_000_000
		}, 100, "", false, false},
		{"never takes cash an accepted Ethereum mint needs", func(f *providerChain, eth *fakeClient) {
			f.balance = 100
			won := testOffer(market, 1, "AWAITING_MINT", "900")
			won.RequestId = ethereumRequest.Hex()
			eth.auctions, eth.offers = []threef.AuctionDto{testAuction(market, 1, ethereumRequest)}, []threef.OfferDto{won}
		}, 100, "", false, false},
		{"too late to bridge for this request", func(f *providerChain, _ *fakeClient) {
			f.balance = 100
			soon := providerNow.Add(30 * time.Minute).Format(time.RFC3339)
			f.client.offers[0].MintDeadline = *threef.NewNullableString(&soon)
		}, 0, "needs 0 for its won requests", false, true},
		{"the recipe no longer burns where the tracking looks", func(f *providerChain, _ *fakeClient) {
			f.offers.remote.tokenMessenger = common.HexToAddress("0x0bad")
		}, 0, "restart to follow it", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProviderChain(t, fixture.Account, fixture.Manager, fixture.Policy, baseRecipeUSDC, usdc, messenger)
			f.ethereum.block = snapshot.BlockNumber
			f.offers.remote.ethereum = fundingRecipeChain{offerTestChain: published, runtime: f.ethereum, account: fixture.Account}
			f.offers.mintExecutor = mintExecutor
			f.offers.workflow.planner = &keeper.Planner{}
			f.ethereum.on(usdc, tokenABI.PackBalanceOf(fixture.Account), func(ethereum.CallMsg) ([]byte, error) { return word(1000), nil })
			// The recipe's one funding source is not answered here, so Ethereum funds its idle 1000.
			eth := &fakeClient{}
			tc.change(f, eth)
			p := &fundProvider{chain: f.offers, ethereum: &offerWorkflow{api: eth, bot: &offerBot{Client: eth}}, cutoff: 40 * time.Minute, now: func() time.Time { return providerNow }, missed: map[common.Address]bool{}}
			outputs, err := p.PrepareRecipe(t.Context(), snapshot, recipe, tree, nil)
			if p.missed[f.request] != tc.wantMiss {
				t.Fatalf("missed window recorded = %t, want %t", p.missed[f.request], tc.wantMiss)
			}
			if tc.want == 0 {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || errors.Is(err, provider.ErrNotReady) == tc.hard {
					t.Fatalf("err = %v, want %q (hard %t)", err, tc.wantErr, tc.hard)
				}
				return
			}
			if err != nil || len(outputs) != 1 || outputs[0].Inputs[0] != big.NewInt(tc.want).String() {
				t.Fatalf("outputs %+v err %v, want %d bridged", outputs, err, tc.want)
			}
			fund, err := readFundRecipe(recipe, tree, fixture.Manager)
			if err != nil || outputs[0].CompactBefore == 0 || outputs[0].CompactBefore != fund.BurnStep {
				t.Fatalf("cash-backed bridge compaction boundary %d, want burn step %d (%v)", outputs[0].CompactBefore, fund.BurnStep, err)
			}
		})
	}
}

func TestChainMintProviderBatchesCompatibleDeposits(t *testing.T) {
	fixture, recipe, tree := loadBaseRecipe(t)
	for _, tc := range []struct {
		name     string
		balance  int64
		batchErr error
		want     int
	}{
		{"both requests fit", 1000, nil, 2},
		{"only one principal fits", 999, nil, 1},
		{"combined policy simulation fails", 1000, errors.New("pair budget exceeded"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProviderChain(t, fixture.Account, fixture.Manager, fixture.Policy, baseRecipeUSDC, common.HexToAddress("0xa0b8"), runtimeMessenger)
			f.balance = tc.balance
			second := common.HexToAddress("0x2000000000000000000000000000000000000002")
			row := f.client.offers[0]
			row.RequestId = second.Hex()
			f.client.offers = append(f.client.offers, row)
			f.remote.on(second, requestABI.PackMintAuthorization(fixture.Manager), func(ethereum.CallMsg) ([]byte, error) {
				return append(word(500), word(9)...), nil
			})
			f.remote.on(second, requestABI.PackAsset(), func(ethereum.CallMsg) ([]byte, error) {
				return addressWord(baseRecipeUSDC), nil
			})
			multicall := accessManagerBinding.GetABI().Methods["multicall"]
			f.remote.on(fixture.Manager, multicall.ID, func(msg ethereum.CallMsg) ([]byte, error) {
				args, err := multicall.Inputs.Unpack(msg.Data[4:])
				if err != nil || msg.From != l2Alias(fixture.Account) {
					t.Fatalf("invalid Base preflight: %v", err)
				}
				if len(args[0].([][]byte)) == 2 {
					return nil, tc.batchErr
				}
				return nil, nil
			})
			p := &chainMintProvider{chain: f.offers, scanWindow: 3 * time.Hour, now: func() time.Time { return providerNow }}
			snapshot := provider.Snapshot{BlockNumber: big.NewInt(200), Account: fixture.Account, Executor: common.HexToAddress("0x10")}
			outputs, err := p.PrepareRecipe(t.Context(), snapshot, recipe, tree, nil)
			if err != nil || len(outputs) != tc.want || outputs[0].Inputs[0] != new(big.Int).SetBytes(f.request.Bytes()).String() {
				t.Fatalf("outputs=%+v err=%v, want %d with earliest request first", outputs, err, tc.want)
			}
			if tc.want == 2 && outputs[1].Inputs[0] != new(big.Int).SetBytes(second.Bytes()).String() {
				t.Fatalf("second deposit binds the wrong request: %+v", outputs[1])
			}
		})
	}
}
