// Package discounts wraps the LiquidLane signed-discounts API shared by solvers.
package discounts

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"

	"github.com/symbioticfi/vault-solver/api/rfqbackendinternal"
	"github.com/symbioticfi/vault-solver/internal/liquidlane"
	"github.com/symbioticfi/vault-solver/internal/observability"
)

const defaultTimeout = 10 * time.Second

// Terms is the signed discount the LiquidLane adapter's discountSwap verifies.
// Amounts/nonce stay as wire strings until a solver maps them into its executor-specific calldata.
type Terms struct {
	Adapter       string
	TokenToRedeem string
	Discount      string
	Signer        string
	Protocol      string
	Nonce         string
	Deadline      int64
}

// Resolved is the fresh signed discount returned at fill time. RequestID comes from X-Request-Id.
type Resolved struct {
	RequestID         string
	DiscountID        string
	DiscountPrecision string
	Discount          Terms
	SignerSignature   string
	ProtocolDeadline  int64
	ProtocolSignature string
	OracleRange       liquidlane.OracleRange
	RecipeHash        common.Hash
}

// ListItem is one currently advertised private discount.
type ListItem struct {
	DiscountID         string
	DiscountPrecision  string
	Adapter            string
	TokenToRedeem      string
	Collateral         string
	CollateralDecimals int
	Discount           string
	Signer             string
	Deadline           int64
	MaxAssets          string
	// BlockNumber is the block maxAssets was read at.
	BlockNumber uint64
	OracleRange liquidlane.OracleRange
}

// List projects discount data and the X-Request-Id header into solver-owned types.
type List struct {
	RequestID string
	Protocol  string
	Discounts []ListItem
}

// Client is a small adapter over the generated rfqbackendinternal client for the shared
// signed-discount endpoints, which live on the backend's /api-internal/v1 surface. The client is
// generated from that surface's own spec, so it addresses those paths directly.
type Client struct {
	api *rfqbackendinternal.APIClient
}

func NewClient(baseURL string) *Client {
	return NewClientWithHTTPClient(baseURL, &http.Client{
		Timeout:   defaultTimeout,
		Transport: observability.TraceTransport(nil, "rfq-discounts"),
	})
}

// NewClientWithHTTPClient permits callers to attach their existing request correlation transport.
func NewClientWithHTTPClient(baseURL string, client *http.Client) *Client {
	cfg := rfqbackendinternal.NewConfiguration()
	cfg.Servers = rfqbackendinternal.ServerConfigurations{{URL: strings.TrimRight(baseURL, "/")}}
	cfg.HTTPClient = client
	return &Client{api: rfqbackendinternal.NewAPIClient(cfg)}
}

// Resolve fetches a fresh signed discount for discountID.
//
// The backend response is an anyOf union of a single resolved discount and a batch. Solvers resolve one
// discountId at a time, so a batch is accepted only when it has exactly one entry.
func (c *Client) Resolve(ctx context.Context, discountID, recipeExecutor string) (*Resolved, error) {
	selector := rfqbackendinternal.NewResolveDiscountRequestOneOf(discountID)
	if recipeExecutor != "" {
		selector.SetRecipeExecutor(recipeExecutor)
	}
	body := rfqbackendinternal.ResolveDiscountRequest{ResolveDiscountRequestOneOf: selector}
	resp, httpResp, err := c.api.RFQAPI.ApiInternalV1DiscountsPost(ctx).ResolveDiscountRequest(body).Execute()
	closeResp(httpResp)
	if err != nil {
		return nil, errors.Errorf("private discounts: resolve: %w", err)
	}
	if resp == nil {
		return nil, errors.New("private discounts: resolve: empty response")
	}
	if single := resp.ResolveDiscountResponseOneOf; single != nil {
		return resolvedFromSingle(httpResp.Header.Get("X-Request-Id"), single)
	}
	if batch := resp.ResolveDiscountResponseOneOf1; batch != nil {
		items := batch.GetDiscounts()
		if len(items) != 1 {
			return nil, errors.Errorf("private discounts: resolve: expected a single discount, got %d", len(items))
		}
		return resolvedFromSingle(httpResp.Header.Get("X-Request-Id"), &items[0])
	}
	return nil, errors.New("private discounts: resolve: response matched neither discount shape")
}

func resolvedFromSingle(requestID string, s *rfqbackendinternal.ResolveDiscountResponseOneOf) (*Resolved, error) {
	bounds, err := liquidlane.ParseOracleRange(s.MinOracleValue, s.MaxOracleValue)
	if err != nil {
		return nil, errors.Errorf("private discounts: resolve %s: %w", s.GetDiscountId(), err)
	}
	var recipeHash common.Hash
	if s.RecipeHash != nil {
		if err := recipeHash.UnmarshalText([]byte(*s.RecipeHash)); err != nil || recipeHash == (common.Hash{}) {
			return nil, errors.Errorf("private discounts: resolve %s: invalid recipeHash %q", s.GetDiscountId(), *s.RecipeHash)
		}
	}
	return &Resolved{
		OracleRange:       bounds,
		RecipeHash:        recipeHash,
		RequestID:         requestID,
		DiscountID:        s.GetDiscountId(),
		DiscountPrecision: s.GetDiscountPrecision(),
		Discount:          termsFromModel(s.GetDiscount()),
		SignerSignature:   s.GetSignerSignature(),
		ProtocolDeadline:  s.GetProtocolDeadline(),
		ProtocolSignature: s.GetProtocolSignature(),
	}, nil
}

func termsFromModel(d rfqbackendinternal.ResolveDiscountResponseOneOfDiscount) Terms {
	return Terms{
		Adapter:       d.GetAdapter(),
		TokenToRedeem: d.GetTokenToRedeem(),
		Discount:      d.GetDiscount(),
		Signer:        d.GetSigner(),
		Protocol:      d.GetProtocol(),
		Nonce:         d.GetNonce(),
		Deadline:      d.GetDeadline(),
	}
}

// ListDiscounts lists currently advertised private discounts.
func (c *Client) ListDiscounts(ctx context.Context) (*List, error) {
	resp, httpResp, err := c.api.RFQAPI.ApiInternalV1DiscountsGet(ctx).Execute()
	closeResp(httpResp)
	if err != nil {
		return nil, errors.Errorf("private discounts: list: %w", err)
	}
	out := &List{}
	if resp == nil {
		return out, nil
	}
	out.RequestID = httpResp.Header.Get("X-Request-Id")
	out.Protocol = resp.GetProtocol()
	gen := resp.GetDiscounts()
	out.Discounts = make([]ListItem, 0, len(gen))
	for i := range gen {
		d := &gen[i]
		blockNumber, err := strconv.ParseUint(d.GetBlockNumber(), 10, 64)
		if err != nil {
			return nil, errors.Errorf("private discounts: list: blockNumber: invalid decimal %q", d.GetBlockNumber())
		}
		bounds, err := liquidlane.ParseOracleRange(d.MinOracleValue, d.MaxOracleValue)
		if err != nil {
			return nil, errors.Errorf("private discounts: list %s: %w", d.GetDiscountId(), err)
		}
		out.Discounts = append(out.Discounts, ListItem{
			OracleRange:        bounds,
			DiscountID:         d.GetDiscountId(),
			DiscountPrecision:  d.GetDiscountPrecision(),
			Adapter:            d.GetAdapter(),
			TokenToRedeem:      d.GetTokenToRedeem(),
			Collateral:         d.GetCollateral(),
			CollateralDecimals: int(d.GetCollateralDecimals()),
			Discount:           d.GetDiscount(),
			Signer:             d.GetSigner(),
			Deadline:           d.GetDeadline(),
			MaxAssets:          d.GetMaxAssets(),
			BlockNumber:        blockNumber,
		})
	}
	return out, nil
}

func closeResp(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
}
