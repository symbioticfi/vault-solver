package threef

import (
	"fmt"
	"net/url"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/vault-solver/internal/parse"
)

// Defaults of the optional per-chain fields; see docs/THREEF-BASE-PLAN.md for how each is used.
const (
	// A bridge started later cannot be delivered and minted before the mint deadline.
	defaultBridgeCutoff = 40 * time.Minute
	// How far back the startup scan looks for burns that were never delivered.
	defaultBurnScanWindow = 7 * 24 * time.Hour
	// Longer than the mint window, so every deposit that could still land is seen.
	defaultDepositScanWindow = 3 * time.Hour
	// Blocks past inclusion before a relay on the chain counts as done.
	defaultChainConfirmations = 1
)

// chainConfig enables 3F auctions on one more chain for the same MerkleAccount. The chain must be an
// OP Stack chain with Circle CCTP v2: the account acts there through an AccessManager it controls
// from Ethereum by its portal alias, so every account action is an Ethereum transaction. The one
// transaction sent on the chain itself is the CCTP relay, receiveMessage from the process signer,
// which needs gas there. Nothing in it names a chain; the portal, CCTP contracts and CCTP domain
// are read from the recipes and the chain.
type chainConfig struct {
	ChainID uint64 `yaml:"chainId"`
	RPCURL  string `yaml:"rpcUrl"`
	// Manager is the AccessManager on that chain: the 3F maker there.
	Manager string `yaml:"manager"`
	Policy  string `yaml:"policy"`
	// FundExecutor and MintExecutor are RecipeExecutors on Ethereum.
	FundExecutor string `yaml:"fundExecutor"`
	MintExecutor string `yaml:"mintExecutor"`
	// APIKeyEnv names the 3F API key for that chain. 3F issues one key per network: the same
	// facilitator signs GenerateFacilitatorApiKey with that network's chain ID.
	APIKeyEnv string `yaml:"apiKeyEnv"`
	// Broker is the facilitator that key belongs to. Unset uses the solver's broker, which is
	// what 3F's onboarding produces: one facilitator, a key and a default maker per network.
	Broker            string `yaml:"broker"`
	BridgeCutoff      string `yaml:"bridgeCutoff"`
	BurnScanWindow    string `yaml:"burnScanWindow"`
	DepositScanWindow string `yaml:"depositScanWindow"`
	// MaxFeeGwei caps the fee per gas of the relay transactions the signer sends on the chain.
	MaxFeeGwei    float64 `yaml:"maxFeeGwei"`
	Confirmations uint64  `yaml:"confirmations"`

	bridgeCutoff, burnScanWindow, depositScanWindow time.Duration
}

func (c *chainConfig) apiConfig(parent config) apiConfig {
	broker := parent.Broker
	if c.Broker != "" {
		broker = c.Broker
	}
	return apiConfig{URL: parent.URL, APIKeyEnv: c.APIKeyEnv, Broker: common.HexToAddress(broker), ChainID: c.ChainID}
}

// validateChains normalizes cfg.Chains in place. Every recipe needs its own executor across the
// whole solver, and one chain appears once.
func validateChains(cfg *config) error {
	if len(cfg.Chains) == 0 {
		if cfg.AttestationURL != "" {
			return errors.New("attestationUrl is set but no chains are configured")
		}
		return nil
	}
	if err := validateURL(cfg.AttestationURL); err != nil {
		return errors.Errorf("attestationUrl: %w", err)
	}
	executors := map[common.Address]string{common.HexToAddress(cfg.Executor): "executor"}
	chains := make(map[uint64]bool, len(cfg.Chains))
	for i := range cfg.Chains {
		c := &cfg.Chains[i]
		if c.ChainID == 0 {
			return errors.Errorf("chains[%d].chainId is required", i)
		}
		name := func(field string) string { return fmt.Sprintf("chains[%d].%s", c.ChainID, field) }
		if chains[c.ChainID] {
			return errors.Errorf("chain %d is configured twice", c.ChainID)
		}
		chains[c.ChainID] = true
		rpc, err := url.Parse(c.RPCURL)
		if err != nil || rpc.Host == "" || rpc.Scheme != "http" && rpc.Scheme != "https" {
			// The URL may carry a provider key, so it is not echoed.
			return errors.Errorf("%s must be an http(s) URL", name("rpcUrl"))
		}
		for _, field := range []struct {
			name     string
			value    *string
			executor bool
		}{{"manager", &c.Manager, false}, {"policy", &c.Policy, false}, {"fundExecutor", &c.FundExecutor, true}, {"mintExecutor", &c.MintExecutor, true}} {
			address, err := parse.NonZeroAddress(*field.value, name(field.name))
			if err != nil {
				return err
			}
			*field.value = address.Hex()
			if !field.executor {
				continue
			}
			if other, taken := executors[address]; taken {
				return errors.Errorf("%s %s is also %s; each recipe needs its own executor", name(field.name), address.Hex(), other)
			}
			executors[address] = name(field.name)
		}
		if c.Broker != "" {
			broker, err := parse.NonZeroAddress(c.Broker, name("broker"))
			if err != nil {
				return err
			}
			c.Broker = broker.Hex()
		}
		if !envName.MatchString(c.APIKeyEnv) {
			return errors.Errorf("%s is not an environment variable name", name("apiKeyEnv"))
		}
		for _, field := range []struct {
			name     string
			raw      string
			fallback time.Duration
			out      *time.Duration
		}{
			{"bridgeCutoff", c.BridgeCutoff, defaultBridgeCutoff, &c.bridgeCutoff},
			{"burnScanWindow", c.BurnScanWindow, defaultBurnScanWindow, &c.burnScanWindow},
			{"depositScanWindow", c.DepositScanWindow, defaultDepositScanWindow, &c.depositScanWindow},
		} {
			if *field.out, err = parse.Duration(field.raw, field.fallback, name(field.name)); err != nil {
				return err
			}
		}
		if c.MaxFeeGwei <= 0 {
			return errors.Errorf("%s must be positive: the signer pays for relays on that chain", name("maxFeeGwei"))
		}
		if c.Confirmations == 0 {
			c.Confirmations = defaultChainConfirmations
		}
	}
	return nil
}
