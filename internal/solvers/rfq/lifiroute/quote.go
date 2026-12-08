package lifiroute

import (
	"context"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strconv"
	"sync"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/lifirouting"
	"github.com/symbioticfi/vault-solver/internal/observability"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/settlementroute"
)

var slippageFraction = regexp.MustCompile(`^0(?:\.[0-9]{1,30})?$`)

var tracer = observability.NewTracer("github.com/symbioticfi/vault-solver/internal/solvers/rfq/lifiroute", "rfq-filler")

type Quote = settlementroute.Quote

type terms struct {
	inputToken  common.Address
	outputToken common.Address
	input       *big.Int
	minimum     *big.Int
	exchange    exchangePolicy
	requested   settlementroute.Terms
}

// Quotes returns all validated routes in descending minimum order, breaking ties by configuration.
func (c *Client) Quotes(ctx context.Context, from, to common.Address, amount *big.Int, requested settlementroute.Terms) (quotes []Quote, err error) {
	ctx, end := tracer.Start(ctx, "rfq.lifi.quote")
	defer func() { end(err) }()
	if amount == nil || amount.Sign() <= 0 || amount.BitLen() > 256 {
		return nil, errors.Errorf("LI.FI input amount %v is not a positive uint256", amount)
	}
	deadline := c.now().Add(c.routeTTL)
	requests, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var apiKey string
	if c.apiKeyEnv != "" {
		apiKey = os.Getenv(c.apiKeyEnv)
		if apiKey == "" {
			return nil, errors.Errorf("LI.FI API key env %q is empty", c.apiKeyEnv)
		}
	}
	chain := strconv.Itoa(ethereumMainnet)
	req := c.api.DefaultAPI.V1QuoteGet(requests).FromChain(chain).ToChain(chain).
		FromToken(from.Hex()).ToToken(to.Hex()).FromAmount(amount.String()).
		FromAddress(c.executor.Hex()).ToAddress(c.executor.Hex()).SlippageScope("route")
	if c.integrator != "" {
		req = req.Integrator(c.integrator)
	}
	if apiKey != "" {
		req = req.XLifiApiKey(apiKey)
	}
	if requested.MaxSlippageBps != nil {
		req = req.Slippage(float32(*requested.MaxSlippageBps) / basisPoints)
	}
	route := terms{inputToken: from, outputToken: to, input: amount, requested: requested}
	quotes, err = c.quoteExchanges(requests, req, route)
	if ctx.Err() != nil {
		return nil, errors.Errorf("LI.FI quote canceled: %w", ctx.Err())
	}
	if err != nil {
		return nil, err
	}
	if now := c.now(); !now.Before(deadline) {
		return nil, errors.Errorf("LI.FI route expired at %s before selection at %s", deadline.UTC(), now.UTC())
	}
	for i := range quotes {
		quotes[i].ValidUntil = deadline
	}
	return quotes, nil
}

func (c *Client) quoteExchanges(ctx context.Context, req lifirouting.ApiV1QuoteGetRequest, route terms) ([]Quote, error) {
	type result struct {
		quote Quote
		err   error
	}
	results := make([]result, len(c.exchanges))
	var group sync.WaitGroup
	for i, policy := range c.exchanges {
		group.Go(func() {
			candidate := route
			candidate.exchange = policy
			quote, err := c.quoteExchange(ctx, req.AllowExchanges([]string{policy.name}), candidate)
			results[i] = result{quote: quote, err: err}
		})
	}
	group.Wait()

	quotes := make([]Quote, 0, len(results))
	var failures []error
	for i, result := range results {
		if result.err != nil {
			reason := errors.Errorf("%s: %w", c.exchanges[i].name, result.err)
			observability.Log(ctx).V(1).Info("declining LI.FI exchange", "exchange", c.exchanges[i].name, "reason", result.err.Error())
			failures = append(failures, reason)
			continue
		}
		quotes = append(quotes, result.quote)
	}
	if len(quotes) == 0 {
		return nil, errors.Errorf("no valid atomic LI.FI route: %w", errors.Join(failures...))
	}
	slices.SortStableFunc(quotes, func(a, b Quote) int { return b.Minimum.Cmp(a.Minimum) })
	return quotes, nil
}

func (c *Client) quoteExchange(ctx context.Context, req lifirouting.ApiV1QuoteGetRequest, route terms) (Quote, error) {
	step, resp, err := req.Execute()
	if resp != nil && resp.Body != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err != nil {
		if ctx.Err() != nil {
			return Quote{}, errors.Errorf("LI.FI route request: %w", ctx.Err())
		}
		if resp != nil && resp.StatusCode >= 400 {
			return Quote{}, errors.Errorf("LI.FI route request returned HTTP %d", resp.StatusCode)
		}
		return Quote{}, errors.Errorf("LI.FI route request: %w", err)
	}
	quote, err := c.validateQuote(step, route)
	if err != nil {
		return Quote{}, err
	}
	route.minimum = quote.Minimum
	data, err := c.validateTransaction(step, route)
	if err != nil {
		return Quote{}, err
	}
	quote.Router = c.router
	quote.Data = data
	quote.Exchange = route.exchange.name
	return quote, nil
}

func (c *Client) validateQuote(step *lifirouting.Step, route terms) (Quote, error) {
	if step == nil || step.Type != "lifi" || step.Estimate == nil || step.RouteSlippage == nil {
		return Quote{}, errors.New("LI.FI response lacks a routing step, estimate or atomic slippage commitment")
	}
	if step.Tool != route.exchange.name {
		return Quote{}, errors.Errorf("LI.FI exchange %q differs from configured %q", step.Tool, route.exchange.name)
	}
	action := &step.Action
	switch {
	case action.FromChainId != ethereumMainnet || action.ToChainId != ethereumMainnet ||
		action.FromToken.ChainId != ethereumMainnet || action.ToToken.ChainId != ethereumMainnet:
		return Quote{}, errors.Errorf("LI.FI action chains %v/%v and token chains %v/%v must all be Ethereum",
			action.FromChainId, action.ToChainId, action.FromToken.ChainId, action.ToToken.ChainId)
	case !sameAddress(action.FromToken.Address, route.inputToken) || !sameAddress(action.ToToken.Address, route.outputToken):
		return Quote{}, errors.Errorf("LI.FI action token pair %s -> %s differs from %s -> %s",
			action.FromToken.Address, action.ToToken.Address, route.inputToken.Hex(), route.outputToken.Hex())
	case !sameAddress(action.GetFromAddress(), c.executor):
		return Quote{}, errors.Errorf("LI.FI action fromAddress %s differs from executor %s", action.GetFromAddress(), c.executor.Hex())
	case !sameAddress(action.GetToAddress(), c.executor):
		return Quote{}, errors.Errorf("LI.FI action toAddress %s differs from executor %s", action.GetToAddress(), c.executor.Hex())
	case action.FromAmount != route.input.String() || step.Estimate.FromAmount != route.input.String():
		return Quote{}, errors.Errorf("LI.FI action/estimate amounts %s/%s differ from settlement %s", action.FromAmount, step.Estimate.FromAmount, route.input)
	case !sameAddress(step.Estimate.ApprovalAddress, c.router) || step.Estimate.GetSkipApproval():
		return Quote{}, errors.Errorf("LI.FI approvalAddress %s and skipApproval %t must require approval for router %s",
			step.Estimate.ApprovalAddress, step.Estimate.GetSkipApproval(), c.router.Hex())
	}
	return c.validateSlippage(step, route)
}

func (c *Client) validateSlippage(step *lifirouting.Step, route terms) (Quote, error) {
	commitment := step.RouteSlippage
	if commitment.Scope != "route" || commitment.Settlement != "atomic" {
		return Quote{}, errors.Errorf("LI.FI commitment scope %q and settlement %q must be route and atomic",
			commitment.Scope, commitment.Settlement)
	}
	if commitment.ToChainId != ethereumMainnet || !sameAddress(commitment.ToTokenAddress, route.outputToken) ||
		!sameAddress(commitment.GetToAddress(), c.executor) {
		return Quote{}, errors.Errorf("LI.FI commitment chain %d, token %s, or recipient %s differ from Ethereum %s to executor %s",
			commitment.ToChainId, commitment.ToTokenAddress, commitment.GetToAddress(), route.outputToken.Hex(), c.executor.Hex())
	}
	slippage, valid := new(big.Rat).SetString(commitment.Slippage)
	if !valid || !slippageFraction.MatchString(commitment.Slippage) {
		return Quote{}, errors.Errorf("LI.FI slippage %q is not a decimal fraction", commitment.Slippage)
	}
	maxBps := int64(settlementroute.MaxSlippageBps)
	if route.requested.MaxSlippageBps != nil {
		maxBps = *route.requested.MaxSlippageBps
	}
	if slippage.Cmp(big.NewRat(maxBps, basisPoints)) > 0 {
		return Quote{}, errors.Errorf("LI.FI slippage %q exceeds allowed slippage of %d bps", commitment.Slippage, maxBps)
	}
	expected, expectedOK := positiveAmount(step.Estimate.ToAmount)
	minimum, minimumOK := positiveAmount(step.Estimate.ToAmountMin)
	if !expectedOK || !minimumOK || minimum.Cmp(expected) > 0 ||
		commitment.ReferenceToAmount != step.Estimate.ToAmount || commitment.MinimumToAmount != step.Estimate.ToAmountMin {
		return Quote{}, errors.Errorf("LI.FI estimate output/minimum %q/%q disagree with commitment %q/%q",
			step.Estimate.ToAmount, step.Estimate.ToAmountMin, commitment.ReferenceToAmount, commitment.MinimumToAmount)
	}
	if required := route.requested.Minimum; required != nil && minimum.Cmp(required) < 0 {
		return Quote{}, errors.Errorf("LI.FI minimum %s is below required signed output %s", minimum, required)
	}
	lowerBound := new(big.Rat).Mul(new(big.Rat).SetInt(expected), new(big.Rat).Sub(big.NewRat(1, 1), slippage))
	if new(big.Rat).SetInt(minimum).Cmp(lowerBound) < 0 {
		return Quote{}, errors.Errorf("LI.FI minimum %s is below the route-wide slippage bound %s for output %s", minimum, lowerBound, expected)
	}
	points := commitment.Checkpoints
	if len(points) != 1 || points[0].ChainId != ethereumMainnet ||
		!sameAddress(points[0].TokenAddress, route.outputToken) || points[0].MinimumAmount != minimum.String() {
		return Quote{}, errors.Errorf("LI.FI checkpoints do not contain exactly one Ethereum minimum %s for token %s", minimum, route.outputToken.Hex())
	}
	percent, _ := new(big.Rat).Mul(slippage, big.NewRat(100, 1)).Float64()
	return Quote{Minimum: minimum, EstimatedAmountOut: expected.String(), SlippageTolerance: percent}, nil
}

func (c *Client) validateTransaction(step *lifirouting.Step, route terms) ([]byte, error) {
	if step.TransactionRequest == nil {
		return nil, errors.New("LI.FI response has no executable transactionRequest")
	}
	// EVM transaction keys are upstream OpenAPI additional properties.
	tx := step.TransactionRequest.AdditionalProperties
	txChain, _ := tx["chainId"].(float64)
	from, _ := tx["from"].(string)
	target, _ := tx["to"].(string)
	value, _ := tx["value"].(string)
	data, _ := tx["data"].(string)
	if txChain != ethereumMainnet {
		return nil, errors.Errorf("LI.FI transaction chain %v differs from Ethereum", tx["chainId"])
	}
	if !sameAddress(from, c.executor) || !sameAddress(target, c.router) {
		return nil, errors.Errorf("LI.FI transaction from/to %q/%q differs from executor/router %s/%s", from, target, c.executor.Hex(), c.router.Hex())
	}
	valueInt, err := hexutil.DecodeBig(value)
	if err != nil || valueInt.Sign() != 0 {
		return nil, errors.Errorf("LI.FI transaction value %q is not zero", value)
	}
	calldata, err := hexutil.Decode(data)
	if err != nil || len(calldata) < 4 {
		return nil, errors.New("LI.FI transaction data is not hexadecimal calldata with a selector")
	}
	if err := c.validateCalldata(calldata, step.IncludedSteps, route); err != nil {
		return nil, err
	}
	return calldata, nil
}

func sameAddress(value string, want common.Address) bool {
	return common.IsHexAddress(value) && common.HexToAddress(value) == want
}

func positiveAmount(value string) (*big.Int, bool) {
	out, ok := new(big.Int).SetString(value, 10)
	return out, ok && out.Sign() > 0 && out.BitLen() <= 256 && out.String() == value
}
