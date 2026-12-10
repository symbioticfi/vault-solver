// Package kyberroute prices and validates the KyberSwap leg of a native RFQ.
package kyberroute

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/kyberswap"
	"github.com/symbioticfi/vault-solver/internal/parse"
	"github.com/symbioticfi/vault-solver/internal/solvers/rfq/settlementroute"
)

const (
	ethereumMainnet = 1
	ethereumSlug    = "ethereum"
	basisPoints     = 10_000
)

type Config struct {
	URL          string `yaml:"url"`
	APIKeyEnv    string `yaml:"apiKeyEnv"`
	ClientID     string `yaml:"clientId"`
	Router       string `yaml:"router"`
	SwapExecutor string `yaml:"swapExecutor"`
	RouteTTLMS   int64  `yaml:"routeTtlMs"`
	TimeoutMS    int64  `yaml:"timeoutMs"`
	Pairs        []Pair `yaml:"pairs"`
}

type Pair struct {
	TokenIn         string `yaml:"tokenIn"`
	SettlementToken string `yaml:"settlementToken"`
	TokenOut        string `yaml:"tokenOut"`
	AutoSlippageBps int64  `yaml:"autoSlippageBps"`
}

// Client is safe for concurrent use. The route and HTTP policies are immutable.
type Client struct {
	api          *kyberswap.APIClient
	clientID     string
	executor     common.Address
	router       common.Address
	swapExecutor common.Address
	timeout      time.Duration
	routeTTL     time.Duration
	pairs        map[[2]common.Address]common.Address
	autoSlippage map[[2]common.Address]int64
	now          func() time.Time
}

func New(cfg *Config, executor common.Address, chainID int64) (*Client, error) {
	if cfg == nil {
		return nil, nil
	}
	if chainID != ethereumMainnet || executor == (common.Address{}) {
		return nil, errors.Errorf("KyberSwap requires Ethereum chain ID %d and a nonzero Executor, got %d and %s",
			ethereumMainnet, chainID, executor.Hex())
	}
	if cfg.RouteTTLMS <= 0 || cfg.RouteTTLMS > (5*time.Minute).Milliseconds() || cfg.TimeoutMS <= 0 || cfg.TimeoutMS >= cfg.RouteTTLMS {
		return nil, errors.Errorf("KyberSwap timeoutMs %d must be positive and below routeTtlMs %d, which must be at most 5 minutes", cfg.TimeoutMS, cfg.RouteTTLMS)
	}
	if strings.TrimSpace(cfg.ClientID) == "" || strings.ContainsAny(cfg.ClientID, "\r\n") {
		return nil, errors.New("KyberSwap clientId must be a nonempty HTTP header value")
	}
	router, err := parse.NonZeroAddress(cfg.Router, "kyberSwapRouting.router")
	if err != nil {
		return nil, err
	}
	swapExecutor, err := parse.NonZeroAddress(cfg.SwapExecutor, "kyberSwapRouting.swapExecutor")
	if err != nil {
		return nil, err
	}
	if router == executor || swapExecutor == executor || swapExecutor == router {
		return nil, errors.Errorf("KyberSwap router %s, swap executor %s and RFQ Executor %s must differ", router.Hex(), swapExecutor.Hex(), executor.Hex())
	}
	client := &Client{
		clientID: cfg.ClientID, executor: executor, router: router, swapExecutor: swapExecutor,
		timeout: time.Duration(cfg.TimeoutMS) * time.Millisecond, routeTTL: time.Duration(cfg.RouteTTLMS) * time.Millisecond, now: time.Now,
	}
	if err := client.parsePairs(cfg.Pairs); err != nil {
		return nil, err
	}
	client.api, err = newAPI(cfg.URL, cfg.APIKeyEnv)
	if err != nil {
		return nil, err
	}
	return client, nil
}

func newAPI(endpoint, apiKeyEnv string) (*kyberswap.APIClient, error) {
	base, err := url.Parse(endpoint)
	if err != nil || base.Host == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery ||
		base.Fragment != "" || base.RawPath != "" || (base.Scheme != "https" && base.Scheme != "http") {
		return nil, errors.New("KyberSwap URL must be an HTTP(S) base without credentials, query or fragment")
	}
	if strings.EqualFold(base.Hostname(), "api.kyberswap.com") && apiKeyEnv == "" {
		return nil, errors.New("KyberSwap production gateway requires apiKeyEnv")
	}
	if apiKeyEnv != "" {
		if base.Scheme != "https" {
			return nil, errors.New("KyberSwap requires HTTPS when apiKeyEnv is configured")
		}
		if os.Getenv(apiKeyEnv) == "" {
			return nil, errors.Errorf("KyberSwap API key env %q is empty", apiKeyEnv)
		}
	}
	apiCfg := kyberswap.NewConfiguration()
	apiCfg.Servers = kyberswap.ServerConfigurations{{URL: strings.TrimRight(base.String(), "/")}}
	apiCfg.HTTPClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if apiKeyEnv != "" {
		apiCfg.HTTPClient.Transport = apiKeyTransport{env: apiKeyEnv}
	}
	return kyberswap.NewAPIClient(apiCfg), nil
}

type apiKeyTransport struct{ env string }

func (t apiKeyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	key := os.Getenv(t.env)
	if key == "" {
		return nil, errors.Errorf("KyberSwap API key env %q is empty", t.env)
	}
	authenticated := req.Clone(req.Context())
	authenticated.Header.Set("X-Api-Key", key)
	return http.DefaultTransport.RoundTrip(authenticated)
}

func (c *Client) parsePairs(pairs []Pair) error {
	if len(pairs) == 0 {
		return errors.New("kyberSwapRouting.pairs must contain at least one route")
	}
	c.pairs = make(map[[2]common.Address]common.Address, len(pairs))
	c.autoSlippage = make(map[[2]common.Address]int64, len(pairs))
	for i, pair := range pairs {
		if err := c.addPair(pair); err != nil {
			return errors.Errorf("kyberSwapRouting pair %d: %w", i, err)
		}
	}
	for pair, settlement := range c.pairs {
		if _, exists := c.pairs[[2]common.Address{pair[0], settlement}]; exists {
			return errors.Errorf("settlement token %s is also a composed destination for %s", settlement.Hex(), pair[0].Hex())
		}
	}
	return nil
}

func (c *Client) addPair(pair Pair) error {
	var tokens [3]common.Address
	for i, value := range []string{pair.TokenIn, pair.SettlementToken, pair.TokenOut} {
		address, err := parse.NonZeroAddress(value, "pair token")
		if err != nil {
			return err
		}
		if address == c.executor || address == c.router || address == c.swapExecutor ||
			address == common.HexToAddress("0xEeeeeEeeeEeEeeEeEeEeeEEEeeeeEeeeeeeeEEeE") {
			return errors.Errorf("pair token %s is a routing contract or the native asset sentinel", address.Hex())
		}
		tokens[i] = address
	}
	in, settlement, out := tokens[0], tokens[1], tokens[2]
	if in == settlement || in == out || settlement == out {
		return errors.Errorf("pair aliases tokenIn %s, settlementToken %s or tokenOut %s", in.Hex(), settlement.Hex(), out.Hex())
	}
	if pair.AutoSlippageBps < 1 || pair.AutoSlippageBps > settlementroute.MaxSlippageBps {
		return errors.Errorf("autoSlippageBps %d must be between 1 and %d", pair.AutoSlippageBps, settlementroute.MaxSlippageBps)
	}
	key := [2]common.Address{in, out}
	if _, exists := c.pairs[key]; exists {
		return errors.Errorf("duplicate pair %s -> %s", in.Hex(), out.Hex())
	}
	conversion := [2]common.Address{settlement, out}
	if prior, exists := c.autoSlippage[conversion]; exists && prior != pair.AutoSlippageBps {
		return errors.Errorf("conflicting autoSlippageBps %d and %d for %s -> %s", prior, pair.AutoSlippageBps, settlement.Hex(), out.Hex())
	}
	c.pairs[key], c.autoSlippage[conversion] = settlement, pair.AutoSlippageBps
	return nil
}

func (*Client) Provider() string { return "kyberswap" }

func (c *Client) Settlement(in, out common.Address) (common.Address, bool) {
	settlement, ok := c.pairs[[2]common.Address{in, out}]
	return settlement, ok
}
