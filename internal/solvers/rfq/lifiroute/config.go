// Package lifiroute validates and prices the atomic ERC-20 conversion leg of an RFQ.
package lifiroute

import (
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/lifirouting"
	"github.com/symbioticfi/vault-solver/internal/parse"
)

const ethereumMainnet = 1
const basisPoints = 10_000
const maxRouteSlippageBps = 500
const maxExchangePolicies = 8

var exchangeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]*$`)

// Config is the opt-in LI.FI policy for a native internal RFQ solver. Addresses
// and exchange calldata selectors are explicitly admitted before granting allowance.
type Config struct {
	URL          string           `yaml:"url"`
	APIKeyEnv    string           `yaml:"apiKeyEnv"`
	Integrator   string           `yaml:"integrator"`
	Router       string           `yaml:"router"`
	FeeForwarder string           `yaml:"feeForwarder"`
	Exchange     string           `yaml:"exchange"` // legacy single-exchange policy
	SwapTarget   string           `yaml:"swapTarget"`
	SwapSpender  string           `yaml:"swapSpender"`
	SwapSelector string           `yaml:"swapSelector"`
	RouteTTLMS   int64            `yaml:"routeTtlMs"`
	TimeoutMS    int64            `yaml:"timeoutMs"`
	Pairs        []Pair           `yaml:"pairs"`
	Exchanges    []ExchangePolicy `yaml:"exchanges"`
}

// ExchangePolicy pins the LI.FI exchange and the call it can perform through the router.
type ExchangePolicy struct {
	Exchange     string `yaml:"exchange"`
	SwapTarget   string `yaml:"swapTarget"`
	SwapSpender  string `yaml:"swapSpender"`
	SwapSelector string `yaml:"swapSelector"`
}

type exchangePolicy struct {
	name            string
	target, spender common.Address
	selector        [4]byte
}

type Pair struct {
	TokenIn         string `yaml:"tokenIn"`
	SettlementToken string `yaml:"settlementToken"`
	TokenOut        string `yaml:"tokenOut"`
}

// Client is safe for concurrent use. Its route policy is immutable after startup.
type Client struct {
	api          *lifirouting.APIClient
	apiKeyEnv    string
	integrator   string
	executor     common.Address
	router       common.Address
	feeForwarder common.Address
	exchanges    []exchangePolicy
	routeTTL     time.Duration
	timeout      time.Duration
	pairs        map[[2]common.Address]common.Address
	now          func() time.Time
}

func New(config *Config, executor common.Address, chainID int64) (*Client, error) {
	if config == nil {
		return nil, nil
	}
	if chainID != ethereumMainnet {
		return nil, errors.Errorf("LI.FI routing requires Ethereum mainnet chain ID %d, got %d", ethereumMainnet, chainID)
	}
	if executor == (common.Address{}) {
		return nil, errors.New("LI.FI routing requires a nonzero executor")
	}
	client := &Client{executor: executor, now: time.Now, apiKeyEnv: config.APIKeyEnv, integrator: config.Integrator}
	if err := client.parsePolicy(config); err != nil {
		return nil, err
	}
	origin, err := url.Parse(config.URL)
	if err != nil || origin.Host == "" || origin.User != nil || origin.RawQuery != "" ||
		origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") ||
		(origin.Scheme != "https" && origin.Scheme != "http") {
		return nil, errors.New("LI.FI URL must be an HTTP(S) origin without credentials, path, query or fragment")
	}
	if config.APIKeyEnv != "" {
		if origin.Scheme != "https" {
			return nil, errors.New("LI.FI requires HTTPS when an API key is configured")
		}
		if os.Getenv(config.APIKeyEnv) == "" {
			return nil, errors.Errorf("LI.FI API key env %q is empty", config.APIKeyEnv)
		}
	}
	apiCfg := lifirouting.NewConfiguration()
	apiCfg.Servers = lifirouting.ServerConfigurations{{URL: origin.Scheme + "://" + origin.Host}}
	apiCfg.HTTPClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	client.api = lifirouting.NewAPIClient(apiCfg)
	return client, nil
}

func (c *Client) parsePolicy(config *Config) error {
	var err error
	c.router, err = c.parseRouteAddress(config.Router, "router")
	if err != nil {
		return err
	}
	c.feeForwarder, err = c.parseRouteAddress(config.FeeForwarder, "feeForwarder")
	if err != nil {
		return err
	}
	if c.router == c.feeForwarder {
		return errors.Errorf("LI.FI router and fee forwarder both use %s", c.router.Hex())
	}
	if err := c.parseExchanges(config); err != nil {
		return err
	}
	if config.RouteTTLMS <= 0 || config.RouteTTLMS > int64((time.Minute*5)/time.Millisecond) {
		return errors.Errorf("LI.FI routeTtlMs %d must be positive and no more than 5 minutes", config.RouteTTLMS)
	}
	if config.TimeoutMS <= 0 || config.TimeoutMS >= config.RouteTTLMS {
		return errors.Errorf("LI.FI timeoutMs %d must be positive and below routeTtlMs %d", config.TimeoutMS, config.RouteTTLMS)
	}
	c.timeout = time.Duration(config.TimeoutMS) * time.Millisecond
	c.routeTTL = time.Duration(config.RouteTTLMS) * time.Millisecond
	return c.parsePairs(config.Pairs)
}

func (c *Client) parseRouteAddress(value, field string) (common.Address, error) {
	address, err := parse.NonZeroAddress(value, "lifiRouting."+field)
	if err != nil {
		return common.Address{}, err
	}
	if address == c.executor {
		return common.Address{}, errors.Errorf("lifiRouting.%s %s aliases the executor", field, address.Hex())
	}
	return address, nil
}

func (c *Client) parseExchanges(config *Config) error {
	policies := config.Exchanges
	legacy := ExchangePolicy{config.Exchange, config.SwapTarget, config.SwapSpender, config.SwapSelector}
	if policies == nil {
		policies = []ExchangePolicy{legacy}
	} else if legacy != (ExchangePolicy{}) {
		return errors.New("lifiRouting.exchanges cannot be combined with legacy exchange, swapTarget, swapSpender or swapSelector fields")
	}
	if len(policies) == 0 || len(policies) > maxExchangePolicies {
		return errors.Errorf("lifiRouting needs 1 to %d exchange policies, got %d", maxExchangePolicies, len(policies))
	}
	c.exchanges = make([]exchangePolicy, 0, len(policies))
	seen := make(map[string]bool, len(policies))
	for _, cfg := range policies {
		if !exchangeName.MatchString(cfg.Exchange) {
			return errors.Errorf("invalid lifiRouting exchange name %q", cfg.Exchange)
		}
		key := strings.ToLower(cfg.Exchange)
		if seen[key] {
			return errors.Errorf("duplicate lifiRouting exchange %q", cfg.Exchange)
		}
		seen[key] = true
		policy, err := c.parseExchange(cfg)
		if err != nil {
			return errors.Errorf("lifiRouting exchange %q: %w", cfg.Exchange, err)
		}
		c.exchanges = append(c.exchanges, policy)
	}
	return nil
}

func (c *Client) parseExchange(cfg ExchangePolicy) (exchangePolicy, error) {
	target, err := c.parseRouteAddress(cfg.SwapTarget, "swapTarget")
	if err != nil {
		return exchangePolicy{}, err
	}
	spender, err := c.parseRouteAddress(cfg.SwapSpender, "swapSpender")
	if err != nil {
		return exchangePolicy{}, err
	}
	if target == c.router || target == c.feeForwarder || spender == c.router || spender == c.feeForwarder {
		return exchangePolicy{}, errors.Errorf("swap target %s and spender %s must differ from router %s and fee forwarder %s",
			target.Hex(), spender.Hex(), c.router.Hex(), c.feeForwarder.Hex())
	}
	selector, err := hexutil.Decode(cfg.SwapSelector)
	if err != nil || len(selector) != 4 {
		return exchangePolicy{}, errors.Errorf("swapSelector %q is not a 4-byte selector", cfg.SwapSelector)
	}
	return exchangePolicy{name: cfg.Exchange, target: target, spender: spender, selector: [4]byte(selector)}, nil
}

func (c *Client) aliasesRoutingContract(address common.Address) bool {
	if address == c.executor || address == c.router || address == c.feeForwarder {
		return true
	}
	for _, policy := range c.exchanges {
		if address == policy.target || address == policy.spender {
			return true
		}
	}
	return false
}

func (c *Client) parsePairs(pairs []Pair) error {
	if len(pairs) == 0 {
		return errors.New("lifiRouting.pairs must contain at least one route")
	}
	c.pairs = make(map[[2]common.Address]common.Address, len(pairs))
	for i, pair := range pairs {
		var addresses [3]common.Address
		for j, value := range []string{pair.TokenIn, pair.SettlementToken, pair.TokenOut} {
			address, err := parse.NonZeroAddress(value, "lifiRouting pair token")
			if err != nil {
				return errors.Errorf("pair %d token %d: %w", i, j, err)
			}
			if c.aliasesRoutingContract(address) || address == common.HexToAddress("0xEeeeeEeeeEeEeeEeEeEeeEEEeeeeEeeeeeeeEEeE") {
				return errors.Errorf("pair %d token %s is a routing contract or the native asset sentinel", i, address.Hex())
			}
			addresses[j] = address
		}
		in, settlement, out := addresses[0], addresses[1], addresses[2]
		if in == settlement || in == out || settlement == out {
			return errors.Errorf("pair %d aliases tokenIn %s, settlementToken %s or tokenOut %s", i, in.Hex(), settlement.Hex(), out.Hex())
		}
		key := [2]common.Address{in, out}
		if _, exists := c.pairs[key]; exists {
			return errors.Errorf("pair %d duplicates %s -> %s", i, in.Hex(), out.Hex())
		}
		c.pairs[key] = settlement
	}
	// If a settlement token is itself configured as an output for the same RWA,
	// the original settlement route would unexpectedly become a composed route.
	for pair, settlement := range c.pairs {
		if _, exists := c.pairs[[2]common.Address{pair[0], settlement}]; exists {
			return errors.Errorf("settlement token %s is also a composed destination for %s", settlement.Hex(), pair[0].Hex())
		}
	}
	return nil
}

func (c *Client) Settlement(tokenIn, tokenOut common.Address) (common.Address, bool) {
	if c == nil {
		return common.Address{}, false
	}
	settlement, ok := c.pairs[[2]common.Address{tokenIn, tokenOut}]
	return settlement, ok
}

// ValidateMaxSlippageBps checks the optional RFQ preference. An absent value selects Auto.
func ValidateMaxSlippageBps(maxSlippage *int64) error {
	if maxSlippage != nil && (*maxSlippage < 1 || *maxSlippage > maxRouteSlippageBps) {
		return errors.Errorf("maxSlippageBps %d must be between 1 and %d", *maxSlippage, maxRouteSlippageBps)
	}
	return nil
}
