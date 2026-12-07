package lifiroute

import (
	"context"
	"math/big"
	"os"
	"regexp"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/lifirouting"
	"github.com/symbioticfi/vault-solver/internal/observability"
)

var slippageFraction = regexp.MustCompile(`^0(?:\.[0-9]{1,30})?$`)

var tracer = observability.NewTracer("github.com/symbioticfi/vault-solver/internal/solvers/rfq/lifiroute", "rfq-filler")

type Quote struct {
	Router     common.Address
	Data       []byte
	Minimum    *big.Int
	Slippage   string
	ValidUntil time.Time
}

type terms struct {
	inputToken  common.Address
	outputToken common.Address
	input       *big.Int
	minimum     *big.Int
}

func (c *Client) Quote(ctx context.Context, from, to common.Address, amount *big.Int, maxSlippage *int64) (quote Quote, err error) {
	ctx, end := tracer.Start(ctx, "rfq.lifi.quote")
	defer func() { end(err) }()
	if amount == nil || amount.Sign() <= 0 || amount.BitLen() > 256 {
		return Quote{}, errors.Errorf("LI.FI input amount %v is not a positive uint256", amount)
	}
	if err := ValidateMaxSlippageBps(maxSlippage); err != nil {
		return Quote{}, err
	}
	requested := c.now()
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	chain := strconv.Itoa(ethereumMainnet)
	req := c.api.DefaultAPI.V1QuoteGet(ctx).FromChain(chain).ToChain(chain).
		FromToken(from.Hex()).ToToken(to.Hex()).FromAmount(amount.String()).
		FromAddress(c.executor.Hex()).ToAddress(c.executor.Hex()).
		SlippageScope("route").AllowExchanges([]string{c.exchange})
	limit := int64(maxRouteSlippageBps)
	if maxSlippage != nil {
		limit = *maxSlippage
		req = req.Slippage(float32(limit) / basisPoints)
	}
	if c.integrator != "" {
		req = req.Integrator(c.integrator)
	}
	if c.apiKeyEnv != "" {
		key := os.Getenv(c.apiKeyEnv)
		if key == "" {
			return Quote{}, errors.Errorf("LI.FI API key env %q is empty", c.apiKeyEnv)
		}
		req = req.XLifiApiKey(key)
	}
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
	deadline := requested.Add(c.routeTTL)
	if now := c.now(); !now.Before(deadline) {
		return Quote{}, errors.Errorf("LI.FI route expired at %s before validation at %s", deadline.UTC(), now.UTC())
	}
	route := terms{inputToken: from, outputToken: to, input: amount}
	minimum, err := c.validateQuote(step, route, limit)
	if err != nil {
		return Quote{}, err
	}
	route.minimum = minimum
	data, err := c.validateTransaction(step, route)
	if err != nil {
		return Quote{}, err
	}
	return Quote{Router: c.router, Data: data, Minimum: minimum, Slippage: step.RouteSlippage.Slippage, ValidUntil: deadline}, nil
}

func (c *Client) validateQuote(step *lifirouting.Step, route terms, limit int64) (*big.Int, error) {
	if step == nil || step.Type != "lifi" || step.Estimate == nil || step.RouteSlippage == nil {
		return nil, errors.New("LI.FI response lacks a routing step, estimate or atomic slippage commitment")
	}
	if step.Tool != c.exchange {
		return nil, errors.Errorf("LI.FI exchange %q differs from configured %q", step.Tool, c.exchange)
	}
	action := &step.Action
	switch {
	case action.FromChainId != ethereumMainnet || action.ToChainId != ethereumMainnet ||
		action.FromToken.ChainId != ethereumMainnet || action.ToToken.ChainId != ethereumMainnet:
		return nil, errors.Errorf("LI.FI action chains %v/%v and token chains %v/%v must all be Ethereum",
			action.FromChainId, action.ToChainId, action.FromToken.ChainId, action.ToToken.ChainId)
	case !sameAddress(action.FromToken.Address, route.inputToken) || !sameAddress(action.ToToken.Address, route.outputToken):
		return nil, errors.Errorf("LI.FI action token pair %s -> %s differs from %s -> %s",
			action.FromToken.Address, action.ToToken.Address, route.inputToken.Hex(), route.outputToken.Hex())
	case !sameAddress(action.GetFromAddress(), c.executor):
		return nil, errors.Errorf("LI.FI action fromAddress %s differs from executor %s", action.GetFromAddress(), c.executor.Hex())
	case !sameAddress(action.GetToAddress(), c.executor):
		return nil, errors.Errorf("LI.FI action toAddress %s differs from executor %s", action.GetToAddress(), c.executor.Hex())
	case action.FromAmount != route.input.String() || step.Estimate.FromAmount != route.input.String():
		return nil, errors.Errorf("LI.FI action/estimate amounts %s/%s differ from settlement %s", action.FromAmount, step.Estimate.FromAmount, route.input)
	case !sameAddress(step.Estimate.ApprovalAddress, c.router) || step.Estimate.GetSkipApproval():
		return nil, errors.Errorf("LI.FI approvalAddress %s and skipApproval %t must require approval for router %s",
			step.Estimate.ApprovalAddress, step.Estimate.GetSkipApproval(), c.router.Hex())
	}
	return c.validateSlippage(step, route, limit)
}

func (c *Client) validateSlippage(step *lifirouting.Step, route terms, limit int64) (*big.Int, error) {
	commitment := step.RouteSlippage
	if commitment.Scope != "route" || commitment.Settlement != "atomic" {
		return nil, errors.Errorf("LI.FI commitment scope %q and settlement %q must be route and atomic",
			commitment.Scope, commitment.Settlement)
	}
	if commitment.ToChainId != ethereumMainnet || !sameAddress(commitment.ToTokenAddress, route.outputToken) ||
		!sameAddress(commitment.GetToAddress(), c.executor) {
		return nil, errors.Errorf("LI.FI commitment chain %d, token %s, or recipient %s differ from Ethereum %s to executor %s",
			commitment.ToChainId, commitment.ToTokenAddress, commitment.GetToAddress(), route.outputToken.Hex(), c.executor.Hex())
	}
	slippage, valid := new(big.Rat).SetString(commitment.Slippage)
	if !valid || !slippageFraction.MatchString(commitment.Slippage) {
		return nil, errors.Errorf("LI.FI slippage %q is not a decimal fraction", commitment.Slippage)
	}
	if slippage.Cmp(big.NewRat(limit, basisPoints)) > 0 {
		return nil, errors.Errorf("LI.FI slippage %q exceeds allowed slippage of %d bps", commitment.Slippage, limit)
	}
	expected, expectedOK := positiveAmount(step.Estimate.ToAmount)
	minimum, minimumOK := positiveAmount(step.Estimate.ToAmountMin)
	if !expectedOK || !minimumOK || minimum.Cmp(expected) > 0 ||
		commitment.ReferenceToAmount != step.Estimate.ToAmount || commitment.MinimumToAmount != step.Estimate.ToAmountMin {
		return nil, errors.Errorf("LI.FI estimate output/minimum %q/%q disagree with commitment %q/%q",
			step.Estimate.ToAmount, step.Estimate.ToAmountMin, commitment.ReferenceToAmount, commitment.MinimumToAmount)
	}
	lowerBound := new(big.Rat).Mul(new(big.Rat).SetInt(expected), new(big.Rat).Sub(big.NewRat(1, 1), slippage))
	if new(big.Rat).SetInt(minimum).Cmp(lowerBound) < 0 {
		return nil, errors.Errorf("LI.FI minimum %s is below the route-wide slippage bound %s for output %s", minimum, lowerBound, expected)
	}
	points := commitment.Checkpoints
	if len(points) != 1 || points[0].ChainId != ethereumMainnet ||
		!sameAddress(points[0].TokenAddress, route.outputToken) || points[0].MinimumAmount != minimum.String() {
		return nil, errors.Errorf("LI.FI checkpoints do not contain exactly one Ethereum minimum %s for token %s", minimum, route.outputToken.Hex())
	}
	return minimum, nil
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
