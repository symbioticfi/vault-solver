package rfq

import (
	"math/big"
	"strconv"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"gopkg.in/yaml.v3"

	"github.com/symbioticfi/vault-solver/internal/liquidlane/connector"
	"github.com/symbioticfi/vault-solver/internal/merklehost"
	"github.com/symbioticfi/vault-solver/internal/parse"
	"github.com/symbioticfi/vault-solver/internal/solver"
	merklerfq "github.com/symbioticfi/vault-solver/internal/solvers/merkle/rfq"
	"github.com/symbioticfi/vault-solver/internal/tokenpolicy"
)

// rawConfig mirrors the YAML shape; strings are parsed into typed values in parseConfig.
type rawConfig struct {
	BackendURL             string             `yaml:"backendUrl"`
	BackendSharedSecretEnv string             `yaml:"backendSharedSecretEnv"`
	ListenAddr             string             `yaml:"listenAddr"`
	QuoteOnly              bool               `yaml:"quoteOnly"`
	Executor               string             `yaml:"executor"`
	ExplicitSwapCalls      bool               `yaml:"explicitSwapCalls"`
	MorphoExecutor         string             `yaml:"morphoExecutor"`
	LoanBufferBps          int                `yaml:"loanBufferBps"`
	Reactor                string             `yaml:"reactor"`
	LiquidityLens          string             `yaml:"liquidityLens"`
	PollIntervalMs         int                `yaml:"pollIntervalMs"`
	QuoteTimeoutMs         int                `yaml:"quoteTimeoutMs"`
	OrderLimit             int                `yaml:"orderLimit"`
	MaxNonceRetries        *int               `yaml:"maxNonceRetries"`
	SolverMode             string             `yaml:"solverMode"`
	TokensToQuote          string             `yaml:"tokensToQuote"`
	PermissionedTokens     []string           `yaml:"permissionedTokens"`
	MinAmountsIn           map[string]string  `yaml:"minAmountsIn"`
	RecipeExecutors        []string           `yaml:"recipeExecutors"`
	Curator                merklehost.Curator `yaml:"curator"`
	Adapters               []string           `yaml:"adapters"`
	Strategy               rawStrategyConfig  `yaml:"strategy"`
}

type rawStrategyConfig struct {
	Name   string    `yaml:"name"`
	Config yaml.Node `yaml:"config"`
}

// Config is the validated, typed RFQ solver configuration.
type Config struct {
	// RecipeExecutors selects connector pricing and Merkle fills instead of native adapters.
	RecipeExecutors []common.Address
	// Curator provides the Merkle permission tree for route discovery and execution.
	Curator merklehost.Curator
	// QuoteOnly serves pricing for a separately operated filler without polling or submitting orders.
	QuoteOnly bool
	// BackendURL is the RFQ backend base URL (orders + discounts).
	BackendURL string
	// BackendSharedSecretEnv names the /quote secret variable, or "internal" for network-only access.
	BackendSharedSecretEnv string
	// ListenAddr is the bind address for the quote HTTP server.
	ListenAddr string
	// Executor is the Executor contract (the on-chain filler identity; the bot EOA must be an authorized
	// caller — added to the Executor's callers allowlist via setCallers by its owner).
	Executor common.Address
	// ExplicitSwapCalls adds adapter calls for native Executors that only run executorData.
	ExplicitSwapCalls bool
	// MorphoExecutor is the LiquidLaneMorphoExecutor that fills orders repaying a Morpho loan with
	// its collateral; optional, such orders fail without it.
	MorphoExecutor common.Address
	// LoanBufferBps lowers loan quotes below what the sale brings; required with MorphoExecutor. The fill pays all
	// the sale brings, so the difference covers interest and price drops, and the borrower gets the rest.
	LoanBufferBps int
	// Reactor is the RFQ Reactor (used at execution time); optional.
	Reactor common.Address
	// LiquidityLens is the optional FrontendLiquidityLens address. When set, LiquidLane swappable headroom
	// is read from the lens's cross-adapter deallocation-cascade estimate instead of each adapter's own
	// getMaxAssets(tokenToRedeem); zero falls back to the adapter getter.
	LiquidityLens common.Address
	// PollInterval is how often the backend is polled for open orders and the minimum wait before
	// a nonce retry.
	PollInterval time.Duration
	// QuoteTimeout bounds one /quote. Keep it below the backend's solver timeout so a slow
	// dependency fails here at Error instead of surfacing as the backend's disconnect.
	QuoteTimeout time.Duration
	// OrderLimit caps how many open orders are fetched per poll.
	OrderLimit int
	// MaxNonceRetries independently bounds additional fresh fills after accepted uncertain execution
	// and additional unsigned attempts after transient or undecoded estimate reverts. Zero disables both retries.
	// Rejected initial nonce conflicts retry within the poll/deadline bounds
	// without spending this budget. Every retry re-fetches the executable order and discount signatures.
	MaxNonceRetries int
	// SolverMode is the deployment profile operators set: "external" (default) or "internal". It drives
	// the discount-API gate (see usesDiscounts); configured adapters scope both quoting and filling:
	//   - external: never calls the internal-only discounts API; adapters are REQUIRED and scope quoting AND filling.
	//   - internal: uses public discounts; adapters (optional) scope both quotes and fills.
	//     Without a list, native adapters are discovered from the backend's discounts.
	SolverMode string
	// TokenPolicy scopes quoted input tokens and enforces single-route fills in permissioned mode.
	TokenPolicy tokenpolicy.Policy
	// MinAmountsIn is the per-input-token minimum request size, keyed by input-token address (config
	// values are decimal strings in the token's BASE UNITS, e.g. "1000000000000000000" for 1e18).
	// A request whose amount is strictly below its token's minimum gets no quote (HTTP 204); an amount
	// equal to the minimum still quotes. A token absent from the map has no minimum. Address keys make
	// the lookup checksum/case-insensitive.
	MinAmountsIn map[common.Address]*big.Int
	// Adapters is the configured LiquidLane adapter universe: in either mode the set quoting/filling is
	// scoped to, and the candidate universe used to build each fresh fill plan. Config carries only adapter addresses;
	// each entry's Vault (adapter.vault()) and Asset (vault.asset()) are resolved on-chain at startup
	// (see reader.resolveVaults) and are fixed for the adapter's lifetime. Empty disables direct fill planning.
	Adapters []recoveryVault
	Strategy StrategyConfig
}

type StrategyConfig struct {
	Name   string
	Config yaml.Node
}

// Solver-mode profiles (see Config.SolverMode).
const (
	solverModeExternal = "external" // permissioned adapters only; no discounts API (default)
	solverModeInternal = "internal" // public discounts API on top of all advertised adapters
)

// Defaults applied when a field is unset.
const (
	defaultListenAddr      = ":42073"
	defaultPollInterval    = 3 * time.Second
	defaultQuoteTimeout    = 900 * time.Millisecond // backend RFQ_SOLVER_TIMEOUT_MS defaults to 1000
	defaultOrderLimit      = 20
	defaultSolverMode      = solverModeExternal
	defaultStrategyName    = "default"
	defaultMaxNonceRetries = 3
)

const bpsDenominator = 10_000

// parseConfig decodes and validates the opaque rfq solver config block.
func parseConfig(node yaml.Node) (*Config, error) {
	var raw rawConfig
	if err := solver.DecodeStrict(node, &raw); err != nil {
		return nil, err
	}
	if len(raw.RecipeExecutors) > 0 && len(raw.Adapters) > 0 {
		return nil, errors.New("adapters and recipeExecutors are mutually exclusive")
	}
	if raw.ExplicitSwapCalls && len(raw.RecipeExecutors) > 0 {
		return nil, errors.New("explicitSwapCalls cannot be enabled with recipeExecutors")
	}
	if raw.BackendURL == "" {
		return nil, errors.New("backendUrl is required")
	}
	if raw.BackendSharedSecretEnv == "" {
		return nil, errors.New("backendSharedSecretEnv is required")
	}
	executor, err := parse.Address(raw.Executor, "executor")
	if err != nil {
		return nil, err
	}
	mode := parse.OrDefault(raw.SolverMode, defaultSolverMode)
	if mode != solverModeExternal && mode != solverModeInternal {
		return nil, errors.Errorf("solverMode: must be %q or %q, got %q", solverModeExternal, solverModeInternal, mode)
	}
	tokenPolicy, err := tokenpolicy.Parse(raw.TokensToQuote, raw.PermissionedTokens)
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		QuoteOnly:              raw.QuoteOnly,
		Curator:                raw.Curator,
		BackendURL:             raw.BackendURL,
		BackendSharedSecretEnv: raw.BackendSharedSecretEnv,
		ListenAddr:             parse.OrDefault(raw.ListenAddr, defaultListenAddr),
		Executor:               executor,
		ExplicitSwapCalls:      raw.ExplicitSwapCalls,
		PollInterval:           defaultPollInterval,
		QuoteTimeout:           defaultQuoteTimeout,
		OrderLimit:             defaultOrderLimit,
		MaxNonceRetries:        defaultMaxNonceRetries,
		SolverMode:             mode,
		TokenPolicy:            tokenPolicy,
		Strategy: StrategyConfig{
			Name:   parse.OrDefault(raw.Strategy.Name, defaultStrategyName),
			Config: raw.Strategy.Config,
		},
	}
	if raw.PollIntervalMs > 0 {
		cfg.PollInterval = time.Duration(raw.PollIntervalMs) * time.Millisecond
	}
	if raw.QuoteTimeoutMs > 0 {
		cfg.QuoteTimeout = time.Duration(raw.QuoteTimeoutMs) * time.Millisecond
	}
	if raw.OrderLimit > 0 {
		cfg.OrderLimit = raw.OrderLimit
	}
	if raw.MaxNonceRetries != nil {
		if *raw.MaxNonceRetries < 0 {
			return nil, errors.New("maxNonceRetries must be non-negative")
		}
		cfg.MaxNonceRetries = *raw.MaxNonceRetries
	}
	if raw.Reactor != "" {
		if cfg.Reactor, err = parse.Address(raw.Reactor, "reactor"); err != nil {
			return nil, err
		}
	}
	if raw.MorphoExecutor != "" {
		if cfg.MorphoExecutor, err = parse.NonZeroAddress(raw.MorphoExecutor, "morphoExecutor"); err != nil {
			return nil, err
		}
	}
	// Without a buffer the interest since the quote would make every full repayment revert.
	if raw.LoanBufferBps < 0 || raw.LoanBufferBps >= bpsDenominator || (raw.LoanBufferBps > 0) != (raw.MorphoExecutor != "") {
		return nil, errors.Errorf("loanBufferBps: must be in (0,%d) with morphoExecutor and unset without it, got %d", bpsDenominator, raw.LoanBufferBps)
	}
	cfg.LoanBufferBps = raw.LoanBufferBps
	if raw.LiquidityLens != "" {
		if cfg.LiquidityLens, err = parse.NonZeroAddress(raw.LiquidityLens, "liquidityLens"); err != nil {
			return nil, err
		}
	}
	for token, amount := range raw.MinAmountsIn {
		field := `minAmountsIn["` + token + `"]`
		addr, aerr := parse.NonZeroAddress(token, field)
		if aerr != nil {
			return nil, aerr
		}
		minIn, berr := parse.Big(amount, field)
		if berr != nil {
			return nil, berr
		}
		if minIn.Sign() <= 0 { // parse.Big accepts negatives; a non-positive floor is a misconfiguration
			return nil, errors.Errorf("%s: must be > 0, got %q", field, amount)
		}
		if cfg.MinAmountsIn == nil {
			cfg.MinAmountsIn = make(map[common.Address]*big.Int, len(raw.MinAmountsIn))
		}
		// Keys differing only in checksum case collide into one address; reject rather than silently
		// letting map order pick a winner.
		if _, dup := cfg.MinAmountsIn[addr]; dup {
			return nil, errors.Errorf("%s: duplicate entry for token %s", field, addr.Hex())
		}
		cfg.MinAmountsIn[addr] = minIn
	}
	for i, a := range raw.Adapters {
		adapter, err := parse.NonZeroAddress(a, "adapters["+strconv.Itoa(i)+"]")
		if err != nil {
			return nil, err
		}
		cfg.Adapters = append(cfg.Adapters, recoveryVault{Adapter: adapter})
	}
	if len(raw.RecipeExecutors) > 0 {
		cfg.RecipeExecutors, err = connector.ParseRecipeExecutors(raw.RecipeExecutors)
		if err != nil {
			return nil, err
		}
		if err := cfg.merkleConfig().Validate(); err != nil {
			return nil, err
		}
	}
	if mode == solverModeExternal && len(cfg.Adapters) == 0 && len(cfg.RecipeExecutors) == 0 {
		return nil, errors.New(`solverMode "external" requires at least one adapters entry`)
	}
	return cfg, nil
}

// usesDiscounts enables signed terms for native internal mode and Merkle connector mode.
func (c *Config) usesDiscounts() bool {
	return c.SolverMode == solverModeInternal || len(c.RecipeExecutors) > 0
}

// restrictsToAdapters scopes both quotes and fills whenever an adapter list is configured.
func (c *Config) restrictsToAdapters() bool {
	return len(c.Adapters) > 0
}

func (c *Config) merkleConfig() merklerfq.Config {
	return merklerfq.Config{BackendURL: c.BackendURL, Executor: c.Executor, MorphoExecutor: c.MorphoExecutor, RecipeExecutors: c.RecipeExecutors, Curator: c.Curator, QuoteOnly: c.QuoteOnly, TokenPolicy: c.TokenPolicy}
}
