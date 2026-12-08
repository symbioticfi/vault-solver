package kyberroute

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/kyberswap"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/settlementroute"
)

var tracer = observability.NewTracer("github.com/symbioticfi/vault-solver/internal/solvers/rfq/kyberroute", "rfq-filler")

type terms struct {
	from, to common.Address
	amount   *big.Int
	bps      int64
	deadline time.Time
	minimum  *big.Int
}

type discoveredRoute struct {
	summary  json.RawMessage
	estimate *big.Int
}

func (c *Client) Quotes(ctx context.Context, from, to common.Address, amount *big.Int, requested settlementroute.Terms) (_ []settlementroute.Quote, err error) {
	ctx, end := tracer.Start(ctx, "rfq.kyberswap.quote")
	defer func() { end(err) }()
	if amount == nil || amount.Sign() <= 0 || amount.BitLen() > 256 {
		return nil, errors.Errorf("KyberSwap input amount %v is not a positive uint256", amount)
	}
	bps, enabled := c.autoSlippage[[2]common.Address{from, to}]
	if !enabled {
		return nil, errors.Errorf("KyberSwap conversion %s -> %s is not configured", from.Hex(), to.Hex())
	}
	if requested.MaxSlippageBps != nil {
		bps = *requested.MaxSlippageBps
	}
	trade := terms{from: from, to: to, amount: amount, bps: bps, deadline: c.now().Add(c.routeTTL).Truncate(time.Second), minimum: requested.Minimum}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	route, err := c.getRoute(ctx, trade)
	if err != nil {
		return nil, err
	}
	if trade.minimum != nil {
		if route.estimate.Cmp(trade.minimum) < 0 {
			return nil, errors.Errorf("KyberSwap route estimate %s is below required signed output %s", route.estimate, trade.minimum)
		}
		trade.bps = signedMinimumBps(route.estimate, trade.minimum)
	}
	quote, err := c.buildRoute(ctx, route.summary, trade)
	if err != nil {
		return nil, err
	}
	if now := c.now(); !now.Before(trade.deadline) {
		return nil, errors.Errorf("KyberSwap deadline %s is not later than current time %s", trade.deadline, now)
	}
	return []settlementroute.Quote{quote}, nil
}

// signedMinimumBps rounds down the allowed price movement to preserve the signed payout.
func signedMinimumBps(estimate, minimum *big.Int) int64 {
	movement := new(big.Int).Sub(estimate, minimum)
	movement.Mul(movement, big.NewInt(basisPoints))
	return min(movement.Quo(movement, estimate).Int64(), settlementroute.MaxSlippageBps)
}

func (c *Client) getRoute(ctx context.Context, trade terms) (_ discoveredRoute, err error) {
	ctx, end := tracer.Start(ctx, "rfq.kyberswap.get_route")
	defer func() { end(err) }()
	response, httpResponse, err := c.api.SwapAPI.GetRoute(ctx, ethereumSlug).XClientId(c.clientID).
		TokenIn(trade.from.Hex()).TokenOut(trade.to.Hex()).AmountIn(trade.amount.String()).
		ExcludeRFQSources(true).GasInclude(true).Execute()
	if err := kyberRequestError("route discovery", httpResponse, err); err != nil {
		return discoveredRoute{}, err
	}
	if response == nil {
		return discoveredRoute{}, errors.New("KyberSwap route discovery returned a null response")
	}
	if response.Code != 0 {
		return discoveredRoute{}, errors.Errorf("KyberSwap route discovery returned code %d", response.Code)
	}
	if !matchesAddress(response.Data.RouterAddress, c.router) {
		return discoveredRoute{}, errors.Errorf("KyberSwap route router %q differs from configured %s", response.Data.RouterAddress, c.router.Hex())
	}
	// API v1 requires this object unchanged. Decode only the fields needed to
	// validate the quote, then forward the original JSON including opaque fields.
	summary := response.Data.RouteSummary
	var reported struct {
		TokenIn   string `json:"tokenIn"`
		TokenOut  string `json:"tokenOut"`
		AmountIn  string `json:"amountIn"`
		AmountOut string `json:"amountOut"`
	}
	if err := json.Unmarshal(summary, &reported); err != nil {
		return discoveredRoute{}, errors.Errorf("decode KyberSwap route summary: %w", err)
	}
	if !matchesAddress(reported.TokenIn, trade.from) || !matchesAddress(reported.TokenOut, trade.to) || reported.AmountIn != trade.amount.String() {
		return discoveredRoute{}, errors.Errorf("KyberSwap route summary input/output %q/%q and input size %q differ from %s/%s and %s",
			reported.TokenIn, reported.TokenOut, reported.AmountIn, trade.from.Hex(), trade.to.Hex(), trade.amount)
	}
	estimate, ok := positiveAmount(reported.AmountOut)
	if !ok {
		return discoveredRoute{}, errors.Errorf("KyberSwap route summary estimate %q is not a positive uint256", reported.AmountOut)
	}
	return discoveredRoute{summary: summary, estimate: estimate}, nil
}

func (c *Client) buildRoute(ctx context.Context, summary json.RawMessage, trade terms) (_ settlementroute.Quote, err error) {
	ctx, end := tracer.Start(ctx, "rfq.kyberswap.build_route")
	defer func() { end(err) }()
	caller := c.executor.Hex()
	body := kyberswap.NewBuildRoutePostBody(summary, caller, caller)
	body.SetDeadline(trade.deadline.Unix())
	body.SetSlippageTolerance(float32(trade.bps))
	body.SetSource(c.clientID)
	response, httpResponse, err := c.api.SwapAPI.PostRouteEncoded(ctx, ethereumSlug).
		XClientId(c.clientID).BuildRoutePostBody(*body).Execute()
	if err := kyberRequestError("route build", httpResponse, err); err != nil {
		return settlementroute.Quote{}, err
	}
	if response == nil {
		return settlementroute.Quote{}, errors.New("KyberSwap route build returned a null response")
	}
	if response.Code != 0 {
		return settlementroute.Quote{}, errors.Errorf("KyberSwap route build returned code %d", response.Code)
	}
	return c.validateBuild(&response.Data, trade)
}

func (c *Client) validateBuild(build *kyberswap.BuildRouteSuccessData, trade terms) (settlementroute.Quote, error) {
	if !matchesAddress(build.RouterAddress, c.router) || build.TransactionValue != "0" || build.AmountIn != trade.amount.String() {
		return settlementroute.Quote{}, errors.Errorf("KyberSwap build router, value and input %q/%q/%q differ from %s/0/%s",
			build.RouterAddress, build.TransactionValue, build.AmountIn, c.router.Hex(), trade.amount)
	}
	estimate, ok := positiveAmount(build.AmountOut)
	if !ok {
		return settlementroute.Quote{}, errors.Errorf("KyberSwap build estimate %q is not a positive uint256", build.AmountOut)
	}
	data, err := hexutil.Decode(build.Data)
	if err != nil {
		return settlementroute.Quote{}, errors.Errorf("decode KyberSwap router hex calldata: %w", err)
	}
	minimum, err := c.validateCalldata(data, trade, estimate)
	if err != nil {
		return settlementroute.Quote{}, err
	}
	if trade.minimum != nil && minimum.Cmp(trade.minimum) < 0 {
		return settlementroute.Quote{}, errors.Errorf("KyberSwap build minimum %s is below required signed output %s", minimum, trade.minimum)
	}
	return settlementroute.Quote{
		Router: c.router, Data: data, Minimum: minimum, ValidUntil: trade.deadline,
		EstimatedAmountOut: estimate.String(), SlippageTolerance: float64(trade.bps) / 100,
	}, nil
}

func kyberRequestError(operation string, response *http.Response, err error) error {
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if response != nil && response.StatusCode >= 300 {
		return errors.Errorf("KyberSwap %s returned HTTP %d", operation, response.StatusCode)
	}
	if err != nil {
		return errors.Errorf("KyberSwap %s: %w", operation, err)
	}
	return nil
}

func matchesAddress(value string, expected common.Address) bool {
	return common.IsHexAddress(value) && common.HexToAddress(value) == expected
}

func positiveAmount(value string) (*big.Int, bool) {
	amount, ok := new(big.Int).SetString(value, 10)
	return amount, ok && amount.Sign() > 0 && amount.BitLen() <= 256 && amount.String() == value
}
