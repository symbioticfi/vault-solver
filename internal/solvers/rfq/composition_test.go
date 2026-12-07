package rfq

import (
	"bytes"
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/settlementroute"
)

var (
	testDestination = common.HexToAddress("0x0000000000000000000000000000000000000789")
	testRouter      = common.HexToAddress("0x0000000000000000000000000000000000000987")
)

type fixtureRouting struct {
	provider    string
	route       settlementroute.Quote
	routes      []settlementroute.Quote
	err         error
	sizes       []*big.Int
	maxSlippage []*int64
}

func (f *fixtureRouting) Provider() string { return f.provider }

func (*fixtureRouting) Settlement(in, out common.Address) (common.Address, bool) {
	return tOut, in == tIn && out == testDestination
}

func (f *fixtureRouting) Quotes(_ context.Context, from, to common.Address, amount *big.Int, maxSlippage *int64) ([]settlementroute.Quote, error) {
	if from != tOut || to != testDestination {
		return nil, errors.Errorf("unexpected route %s -> %s", from, to)
	}
	f.sizes = append(f.sizes, new(big.Int).Set(amount))
	f.maxSlippage = append(f.maxSlippage, maxSlippage)
	if f.err != nil || f.routes != nil {
		return f.routes, f.err
	}
	return []settlementroute.Quote{f.route}, nil
}

func TestComposedQuotePreservesFinalToken(t *testing.T) {
	for _, tc := range []struct {
		provider string
		applied  string
		manual   *int64
	}{
		{provider: "lifi", applied: "0.005000001", manual: i64Ptr(70)},
		{provider: "kyberswap", applied: "0.0005"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			srv := testServer()
			body := validQuoteBody()
			body.TokenOut = testDestination.Hex()
			body.MaxSlippageBps = tc.manual
			routing := &fixtureRouting{provider: tc.provider, routes: []settlementroute.Quote{
				{Minimum: big.NewInt(998000), EstimatedAmountOut: "1003000", Slippage: tc.applied},
				{Minimum: big.NewInt(997000), EstimatedAmountOut: "1004000", Slippage: "0.007"},
			}}
			srv.quotes.routing = routing
			decision, err := srv.quotes.quote(t.Context(), &body)
			if err != nil || decision.response == nil {
				t.Fatalf("composed quote: response %v, reason %q, error %v", decision.response, decision.reason, err)
			}
			if len(routing.sizes) != 1 || routing.sizes[0].String() != "1000000" ||
				decision.response.TokenOut != lowerAddr(testDestination) || decision.response.AmountOut != "998000" ||
				decision.response.EstimatedAmountOut != "1003000" || routing.maxSlippage[0] != tc.manual ||
				decision.response.Conversion == nil || decision.response.Conversion.Provider != tc.provider ||
				decision.response.Conversion.SettlementToken != lowerAddr(tOut) || decision.response.Conversion.Slippage != tc.applied {
				t.Fatalf("quote = %+v, settlement amounts = %v", decision.response, routing.sizes)
			}

			body.TokenOut = tOut.Hex()
			decision, err = srv.quotes.quote(t.Context(), &body)
			if err != nil || decision.response == nil || decision.response.AmountOut != "1000000" ||
				decision.response.EstimatedAmountOut != "" || decision.response.Conversion != nil || len(routing.sizes) != 1 {
				t.Fatalf("direct quote = %+v, error %v, settlement amounts = %v", decision.response, err, routing.sizes)
			}
		})
	}
}

func TestComposedQuoteDeclinesEmptyRoute(t *testing.T) {
	srv := testServer()
	srv.quotes.routing = &fixtureRouting{provider: "kyberswap", routes: []settlementroute.Quote{}}
	body := validQuoteBody()
	body.TokenOut = testDestination.Hex()
	decision, err := srv.quotes.quote(t.Context(), &body)
	if err != nil || decision.response != nil || decision.outcome != quoteDecisionStrategyDeclined {
		t.Fatalf("quote without a route was not declined: %+v, error %v", decision, err)
	}
}

func TestComposedQuoteRejectsInvalidSlippage(t *testing.T) {
	for _, limit := range []int64{0, 501} {
		srv := testServer()
		routing := &fixtureRouting{}
		srv.quotes.routing = routing
		body := validQuoteBody()
		body.TokenOut = testDestination.Hex()
		body.MaxSlippageBps = i64Ptr(limit)
		decision, err := srv.quotes.quote(t.Context(), &body)
		if err == nil || decision.response != nil || len(routing.sizes) != 0 {
			t.Fatalf("invalid cap %d produced quote %v, error %v and provider calls %v", limit, decision.response, err, routing.sizes)
		}
	}
}

func TestComposedFillRequotesAndUsesFinalSignedAmount(t *testing.T) {
	for _, tc := range []struct {
		name       string
		minimum    int64
		validUntil time.Time
		err        error
		empty      bool
		send       bool
		retry      bool
	}{
		{name: "accepted", minimum: 920000, validUntil: time.Unix(20, 0), send: true},
		{name: "slippage", minimum: 899999, validUntil: time.Unix(20, 0), retry: true},
		{name: "route expired", minimum: 920000, validUntil: time.Unix(-1, 0)},
		{name: "no route", err: errors.New("LI.FI route returned 404")},
		{name: "empty route result", empty: true, validUntil: time.Unix(20, 0), retry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, be := fillFixtures(t)
			tx := &fakeTxm{result: confirmedTxResult()}
			e := newExec(t, st, be, tx)
			router := &fixtureRouting{provider: "lifi", route: settlementroute.Quote{Router: testRouter, Data: []byte{1, 2, 3, 4}, Minimum: big.NewInt(tc.minimum), ValidUntil: tc.validUntil}, err: tc.err}
			if tc.empty {
				router.routes = []settlementroute.Quote{}
			}
			e.routing = router
			order := sampleOrder()
			order.Outputs[0].Token = testDestination
			order.Request.Outputs[0].Token = testDestination
			raw, err := orderTupleArgs.Pack(order)
			if err != nil {
				t.Fatal(err)
			}
			be.executable.EncodedOrder = strPtr(hexutil.Encode(raw))
			be.executable.Outputs[0].Token = testDestination.Hex()
			be.executable.MaxSlippageBps = i64Ptr(70)
			syncCycle(t.Context(), e)

			if len(router.sizes) != 1 || router.sizes[0].String() != "900000" || router.maxSlippage[0] == nil || *router.maxSlippage[0] != 70 {
				t.Fatalf("route request sizes %v, want settlement 900000", router.sizes)
			}
			if !tc.send {
				if tx.calls != 0 {
					t.Fatalf("transaction sent despite %s", tc.name)
				}
				if !tc.retry {
					return
				}
				if rec := st.order("o1"); rec.Status != statusSubmitting {
					t.Fatalf("unfillable route ended the open order: %+v", rec)
				}
				router.route.Minimum = big.NewInt(920000)
				router.routes = nil
				syncCycle(t.Context(), e)
				if len(router.sizes) != 2 || router.maxSlippage[1] == nil || *router.maxSlippage[1] != 70 {
					t.Fatalf("retry did not refresh LI.FI route, got %d route calls", len(router.sizes))
				}
			}
			if tx.calls != 1 || !tx.lastReq.Deadline.Equal(tc.validUntil) {
				t.Fatalf("tx calls %d, deadline %v, want 1 and %v", tx.calls, tx.lastReq.Deadline, tc.validUntil)
			}
			args, err := executorABI.Methods["fill"].Inputs.Unpack(tx.lastReq.Data[4:])
			if err != nil {
				t.Fatal(err)
			}
			data, ok := args[4].([]byte)
			if !ok {
				t.Fatalf("executorData is %T", args[4])
			}
			want, err := executorCallsArgs.Pack(conversionCalls(tOut, big.NewInt(900000), router.route))
			if err != nil {
				t.Fatal(err)
			}
			if hexutil.Encode(data) != hexutil.Encode(want) {
				t.Fatal("composed fill did not append conversion calls to executorData")
			}
		})
	}
}

func TestComposedFillFallsBackBeforeSending(t *testing.T) {
	st, be := fillFixtures(t)
	tx := &fakeTxm{result: confirmedTxResult()}
	e := newExec(t, st, be, tx)
	order := sampleOrder()
	order.Outputs[0].Token = testDestination
	order.Request.Outputs[0].Token = testDestination
	raw, err := orderTupleArgs.Pack(order)
	if err != nil {
		t.Fatal(err)
	}
	be.executable.EncodedOrder = strPtr(hexutil.Encode(raw))
	be.executable.Outputs[0].Token = testDestination.Hex()

	topData, fallbackData := []byte("top route payload"), []byte("fallback route payload")
	expiry := time.Now().Add(10 * time.Second)
	e.now = time.Now
	e.reader.(*fakeRecoveryReader).chainTime = time.Now()
	e.routing = &fixtureRouting{provider: "lifi", routes: []settlementroute.Quote{
		{Router: testRouter, Data: topData, Minimum: big.NewInt(920000), ValidUntil: expiry, Exchange: "top"},
		{Router: testRouter, Data: fallbackData, Minimum: big.NewInt(910000), ValidUntil: expiry, Exchange: "fallback"},
		{Router: testRouter, Data: []byte("under floor payload"), Minimum: big.NewInt(899999), ValidUntil: expiry, Exchange: "under"},
	}}
	var simulations int
	e.simulateFill = func(_ context.Context, data []byte) error {
		simulations++
		switch {
		case simulations == 1 && bytes.Contains(data, topData):
			return errors.New("top route reverts in a full Executor call")
		case simulations == 2 && bytes.Contains(data, fallbackData):
			return nil
		default:
			t.Fatalf("simulation %d did not use the expected route", simulations)
			return nil
		}
	}
	syncCycle(t.Context(), e)
	if simulations != 2 || tx.calls != 1 || !bytes.Contains(tx.lastReq.Data, fallbackData) {
		t.Fatalf("simulations %d, sends %d, submitted fallback route %t", simulations, tx.calls, bytes.Contains(tx.lastReq.Data, fallbackData))
	}
}
