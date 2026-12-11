package iris

import (
	"context"
	"math/big"
	"testing"

	"github.com/ethereum/go-ethereum"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/symbioticfi/vault-solver/api/bindings/iris/core"
	"github.com/symbioticfi/vault-solver/internal/observability"
)

// takeChain serves a head and the Take logs of the queried range.
type takeChain struct {
	fakeChain

	logs    []types.Log
	queries []ethereum.FilterQuery
}

func (c *takeChain) FilterLogs(_ context.Context, q ethereum.FilterQuery) ([]types.Log, error) {
	c.queries = append(c.queries, q)
	return c.logs, nil
}

func takeLog(t *testing.T, solver common.Address) types.Log {
	t.Helper()
	event := irisBinding.GetABI().Events[core.IrisTakeEventName]
	quote := core.Quote{Solver: solver, Debt: big.NewInt(1000), Bond: big.NewInt(10), FixedRate: big.NewInt(1)}
	for _, n := range []**big.Int{&quote.Collateral, &quote.Duration, &quote.OverdueRate, &quote.OverduePeriod,
		&quote.BondLltv, &quote.VenueBitmap, &quote.VenueId, &quote.Deadline, &quote.Nonce} {
		*n = new(big.Int)
	}
	data, err := event.Inputs.NonIndexed().Pack(quote, big.NewInt(0), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	return types.Log{Topics: []common.Hash{event.ID, {}, {}}, Data: data}
}

func TestCountTakesCountsOnlyTheAccountsTakesAfterStart(t *testing.T) {
	account, iris := common.HexToAddress("0xa1"), common.HexToAddress("0x1215")
	chain := &takeChain{head: &types.Header{Number: big.NewInt(100)}}
	m, _ := observability.NewMetrics()
	s := &Solver{cfg: Config{Iris: iris, Account: account}, chain: chain, metrics: newMetrics(m)}

	if err := s.countTakes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(chain.queries) != 0 || s.takesFrom != 101 {
		t.Fatalf("first scan read %d log ranges and starts the next at %d, want none and 101", len(chain.queries), s.takesFrom)
	}

	chain.head = &types.Header{Number: big.NewInt(105)}
	chain.logs = []types.Log{takeLog(t, account), takeLog(t, common.HexToAddress("0xb2"))}
	if err := s.countTakes(context.Background()); err != nil {
		t.Fatal(err)
	}
	q := chain.queries[0]
	if q.FromBlock.Uint64() != 101 || q.ToBlock.Uint64() != 105 || q.Addresses[0] != iris {
		t.Fatalf("query blocks %v to %v on %v, want 101 to 105 on %v", q.FromBlock, q.ToBlock, q.Addresses, iris)
	}
	if got := testutil.ToFloat64(s.metrics.taken); got != 1 {
		t.Fatalf("takes counted %v, want 1 (the other solver's take is not ours)", got)
	}

	chain.logs = nil
	if err := s.countTakes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(chain.queries) != 1 {
		t.Fatalf("scanned again with no new block: %d queries", len(chain.queries))
	}
}
