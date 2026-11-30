//go:build integration

package merklerecipe

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"net"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/symbioticfi/merkle-executor/sdk/protocolio"
	"github.com/symbioticfi/merkle-executor/sdk/recipes"
)

// anvilChain reads a local Anvil node, with the code override the lens needs.
type anvilChain struct {
	*ethclient.Client

	t    *testing.T
	from common.Address
}

func (c *anvilChain) CallContractWithCode(ctx context.Context, msg ethereum.CallMsg, block *big.Int, code []byte) ([]byte, error) {
	var raw hexutil.Bytes
	err := c.Client.Client().CallContext(ctx, &raw, "eth_call", protocolio.CallArgument(msg), hexutil.EncodeBig(block), map[common.Address]any{*msg.To: map[string]any{"code": hexutil.Bytes(code)}})
	return raw, err
}

// send mines one transaction from the node's unlocked account and returns its receipt.
func (c *anvilChain) send(to *common.Address, data []byte) *types.Receipt {
	c.t.Helper()
	call := map[string]any{"from": c.from, "data": hexutil.Bytes(data)}
	if to != nil {
		call["to"] = *to
	}
	var hash common.Hash
	if err := c.Client.Client().CallContext(c.t.Context(), &hash, "eth_sendTransaction", call); err != nil {
		c.t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		receipt, err := c.TransactionReceipt(c.t.Context(), hash)
		if err == nil && receipt.Status == types.ReceiptStatusSuccessful {
			return receipt
		}
		if err == nil || time.Now().After(deadline) {
			c.t.Fatalf("transaction %s: receipt %+v err %v", hash, receipt, err)
		}
	}
}

func selector(signature string) []byte { return crypto.Keccak256([]byte(signature))[:4] }

func words(values ...[]byte) []byte {
	var packed []byte
	for _, value := range values {
		packed = append(packed, common.LeftPadBytes(value, 32)...)
	}
	return packed
}

func startAnvil(t *testing.T) *anvilChain {
	t.Helper()
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	_ = listener.Close()
	executable, err := exec.LookPath("anvil")
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), executable, "--host", "127.0.0.1", "--port", port, "--silent")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	var raw *rpc.Client
	var accounts []common.Address
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if raw, err = rpc.DialContext(t.Context(), "http://127.0.0.1:"+port); err == nil {
			if err = raw.CallContext(t.Context(), &accounts, "eth_accounts"); err == nil {
				break
			}
			raw.Close()
		}
		if time.Now().After(deadline) {
			t.Fatal("local Anvil failed to start", err)
		}
	}
	t.Cleanup(raw.Close)
	return &anvilChain{Client: ethclient.NewClient(raw), t: t, from: accounts[0]}
}

// Two venues pay out of one pool and each reports the whole pool as its limit. The limits add up
// to more than the pool holds; replaying the withdrawals in order finds what is really there.
func TestAnvilSimulatedFundingSharedLiquidity(t *testing.T) {
	raw, err := os.ReadFile("testdata/funding/artifacts.json")
	if err != nil {
		t.Fatal(err)
	}
	var artifacts map[string]hexutil.Bytes
	if err := json.Unmarshal(raw, &artifacts); err != nil {
		t.Fatal(err)
	}
	chain := startAnvil(t)
	deploy := func(name string, arguments ...[]byte) common.Address {
		return chain.send(nil, append(bytes.Clone(artifacts[name]), words(arguments...)...)).ContractAddress
	}
	token := deploy("FixtureToken")
	pool := deploy("FixturePool", token.Bytes())
	first := deploy("FixtureVenue", pool.Bytes(), big.NewInt(100).Bytes())
	second := deploy("FixtureVenue", pool.Bytes(), big.NewInt(80).Bytes())
	holder := deploy("FixtureAccount")
	chain.send(&token, append(selector("mint(address,uint256)"), words(holder.Bytes(), big.NewInt(30).Bytes())...))
	chain.send(&token, append(selector("mint(address,uint256)"), words(pool.Bytes(), big.NewInt(100).Bytes())...))

	// One leaf per venue: withdraw(uint256) with the amount free. Each proves against the other.
	leaf := func(venue common.Address) recipes.Leaf {
		leaf := recipes.Leaf{Target: venue, Value: new(big.Int), Data: append(selector("withdraw(uint256)"), make([]byte, 32)...), DataMask: append(make([]byte, 4), bytes.Repeat([]byte{0xff}, 32)...)}
		if leaf.Hash, err = recipes.HashLeaf(leaf); err != nil {
			t.Fatal(err)
		}
		return leaf
	}
	a, b := leaf(first), leaf(second)
	a.Proof, b.Proof = []common.Hash{b.Hash}, []common.Hash{a.Hash}
	low, high := a.Hash, b.Hash
	if low.Cmp(high) > 0 {
		low, high = high, low
	}
	tree := &recipes.Tree{Root: crypto.Keccak256Hash(low[:], high[:]), Leaves: []recipes.Leaf{a, b}}

	limit := func(venue common.Address) []byte {
		encoded, err := queryArguments.Pack(venue, selector("limit()"), []*big.Int{}, new(big.Int))
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	withdraw := func(from recipes.Leaf, amount *big.Int) []byte {
		payload, err := manage.Pack(amount, [][32]byte{from.Hash}, [][]*big.Int{{new(big.Int).Or(new(big.Int).Lsh(big.NewInt(4), 224), amount)}})
		return step(t, recipes.Manage, payload, err)
	}
	wanted := word(recipes.Input, 0)
	recipe := recipes.Recipe{
		Queries: [][]byte{cashQuery(t, token, holder), limit(first), limit(second)},
		Steps: [][]byte{
			arithmetic(t, recipes.LessOrEqual, wanted, word(recipes.Literal, 50)), // 0: at most 50 a run
			read(t, 0), // 1: balance
			arithmetic(t, recipes.SaturatingSub, wanted, result(1)), // 2: shortfall
			read(t, 1), // 3: the first venue can pay
			arithmetic(t, recipes.Min, result(2), result(3)),        // 4
			withdraw(a, result(4)),                                  // 5
			read(t, 0),                                              // 6: balance after the first venue
			arithmetic(t, recipes.Sub, result(6), result(1)),        // 7
			arithmetic(t, recipes.Equal, result(7), result(4)),      // 8: it paid what was asked
			arithmetic(t, recipes.SaturatingSub, wanted, result(6)), // 9: still missing
			read(t, 2), // 10: the second venue can pay
			arithmetic(t, recipes.Min, result(9), result(10)), // 11
			withdraw(b, result(11)),                           // 12
			arithmetic(t, recipes.LessOrEqual, word(recipes.Literal, 1), word(recipes.Literal, 0)), // 13: what follows funding; fails if run
		},
	}
	latest, err := chain.BlockNumber(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// The lens is placed at the executor's address for the call, so any unused address serves.
	lensExecutor, lensCaller := common.HexToAddress("0xe1ec"), common.HexToAddress("0xca11")
	at := new(big.Int).SetUint64(latest)

	estimate, err := FundingCapacity(t.Context(), chain, lensExecutor, at, recipe, token, holder, big.NewInt(30))
	if err != nil || estimate.Int64() != 210 {
		t.Fatalf("estimate = %v err %v, want cash 30 plus limits 100 and 80", estimate, err)
	}
	snapshot := recipes.Snapshot{BlockNumber: latest, Executor: lensExecutor, Account: holder, Caller: lensCaller, Root: tree.Root}
	simulated, err := SimulatedFunding(t.Context(), chain, snapshot, recipe, tree, token, holder)
	if err != nil || simulated.Int64() != 130 {
		t.Fatalf("simulated = %v err %v, want cash 30 plus the pool's 100", simulated, err)
	}
	// Nothing was sent: the account still holds its cash.
	balance, err := chain.CallContract(t.Context(), ethereum.CallMsg{To: &token, Data: balanceOfCall(holder)}, nil)
	if err != nil || new(big.Int).SetBytes(balance).Int64() != 30 {
		t.Fatalf("balance after simulating = %x err %v, want 30", balance, err)
	}
}
