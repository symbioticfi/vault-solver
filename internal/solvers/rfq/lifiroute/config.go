// Package lifiroute validates and prices the atomic ERC-20 conversion leg of an RFQ.
package lifiroute

import (
	"math/big"
	"net/http"
	"net/url"
	"os"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/api/lifirouting"
	"github.com/symbioticfi/vault-solver/internal/parse"
)

const ethereumMainnet = 1
const basisPoints = 10_000

// Config is the opt-in LI.FI policy for a native internal RFQ solver. Addresses
// and exchange calldata selectors are explicitly admitted before granting allowance.
type Config struct {
	URL            string `yaml:"url"`
	APIKeyEnv      string `yaml:"apiKeyEnv"`
	Router         string `yaml:"router"`
	FeeForwarder   string `yaml:"feeForwarder"`
	Exchange       string `yaml:"exchange"`
	SwapTarget     string `yaml:"swapTarget"`
	SwapSpender    string `yaml:"swapSpender"`
	SwapSelector   string `yaml:"swapSelector"`
	SlippageBps    int64  `yaml:"slippageBps"`
	QuoteBufferBps int64  `yaml:"quoteBufferBps"`
	RouteTTLMS     int64  `yaml:"routeTtlMs"`
	TimeoutMS      int64  `yaml:"timeoutMs"`
	Pairs          []Pair `yaml:"pairs"`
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
	executor     common.Address
	router       common.Address
	feeForwarder common.Address
	exchange     string
	swapTarget   common.Address
	swapSpender  common.Address
	swapSelector []byte
	slippageBps  int64
	quoteBuffer  int64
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
	client := &Client{executor: executor, now: time.Now, apiKeyEnv: config.APIKeyEnv}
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
	for _, field := range []struct {
		name  string
		value string
		dst   *common.Address
	}{
		{"router", config.Router, &c.router}, {"feeForwarder", config.FeeForwarder, &c.feeForwarder},
		{"swapTarget", config.SwapTarget, &c.swapTarget}, {"swapSpender", config.SwapSpender, &c.swapSpender},
	} {
		address, err := parse.NonZeroAddress(field.value, "lifiRouting."+field.name)
		if err != nil {
			return err
		}
		if address == c.executor {
			return errors.Errorf("lifiRouting.%s %s aliases the executor", field.name, address.Hex())
		}
		*field.dst = address
	}
	if c.router == c.feeForwarder || c.router == c.swapTarget || c.router == c.swapSpender ||
		c.feeForwarder == c.swapTarget || c.feeForwarder == c.swapSpender {
		return errors.New("LI.FI router and fee forwarder must be distinct from the swap target and spender")
	}
	c.exchange = config.Exchange
	if c.exchange == "" {
		return errors.New("lifiRouting.exchange is required")
	}
	selector, err := hexutil.Decode(config.SwapSelector)
	if err != nil || len(selector) != 4 {
		return errors.Errorf("lifiRouting.swapSelector %q is not a 4-byte selector", config.SwapSelector)
	}
	c.swapSelector = selector
	if config.SlippageBps <= 0 || config.QuoteBufferBps <= 0 ||
		config.SlippageBps >= basisPoints || config.QuoteBufferBps >= basisPoints {
		return errors.Errorf("LI.FI slippage %d and quote buffer %d must be positive and below %d bps",
			config.SlippageBps, config.QuoteBufferBps, basisPoints)
	}
	if config.RouteTTLMS <= 0 || config.RouteTTLMS > int64((time.Minute*5)/time.Millisecond) {
		return errors.Errorf("LI.FI routeTtlMs %d must be positive and no more than 5 minutes", config.RouteTTLMS)
	}
	if config.TimeoutMS <= 0 || config.TimeoutMS >= config.RouteTTLMS {
		return errors.Errorf("LI.FI timeoutMs %d must be positive and below routeTtlMs %d", config.TimeoutMS, config.RouteTTLMS)
	}
	c.timeout = time.Duration(config.TimeoutMS) * time.Millisecond
	c.slippageBps, c.quoteBuffer = config.SlippageBps, config.QuoteBufferBps
	c.routeTTL = time.Duration(config.RouteTTLMS) * time.Millisecond
	return c.parsePairs(config.Pairs)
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
			if address == c.executor || address == c.router || address == c.feeForwarder ||
				address == c.swapTarget || address == c.swapSpender || address == common.HexToAddress("0xEeeeeEeeeEeEeeEeEeEeeEEEeeeeEeeeeeeeEEeE") {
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

// OfferAmount leaves room for a fresh route to move down between quote and award.
func (c *Client) OfferAmount(minimum *big.Int) *big.Int {
	return new(big.Int).Div(new(big.Int).Mul(minimum, big.NewInt(basisPoints-c.quoteBuffer)), big.NewInt(basisPoints))
}
