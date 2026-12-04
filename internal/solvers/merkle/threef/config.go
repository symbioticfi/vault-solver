package threef

import (
	"path/filepath"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-errors/errors"
	"github.com/symbioticfi/merkle-executor/sdk/permissions"
	"github.com/symbioticfi/vault-solver/internal/merklehost"
	"github.com/symbioticfi/vault-solver/internal/parse"
	"github.com/symbioticfi/vault-solver/internal/solver"
	"gopkg.in/yaml.v3"
)

const pollInterval = 15 * time.Second
const operationTimeout = 30 * time.Second

// defaultOfferExpiryBuffer is added to an auction's solve start when offerExpiryBuffer is unset: two
// hours of solve-window slack, as the non-Merkle 3F solver uses. An offer only has to outlast its
// acceptance; the mint window is separate and starts then.
const defaultOfferExpiryBuffer = 2 * time.Hour

type config struct {
	Mode      string             `yaml:"mode"`
	Executor  string             `yaml:"executor"`
	Policy    string             `yaml:"policy"`
	Curator   merklehost.Curator `yaml:"curator"`
	URL       string             `yaml:"url"`
	APIKeyEnv string             `yaml:"apiKeyEnv"`
	Broker    string             `yaml:"broker"`
	// OfferExpiryBuffer is added to an auction's solve start to set an offer's expiration.
	OfferExpiryBuffer string `yaml:"offerExpiryBuffer"`
	// Chains adds 3F auctions on other chains, one entry per chain ID; empty leaves the solver on
	// Ethereum only.
	Chains []chainConfig `yaml:"chains"`
	// AttestationURL is the Circle attestation API origin; required with Chains.
	AttestationURL string `yaml:"attestationUrl"`
	// BridgeReservationsFile is the durable allocation journal for remote send mode.
	BridgeReservationsFile string `yaml:"bridgeReservationsFile"`

	offerExpiryBuffer time.Duration
}

func (c config) apiConfig() apiConfig {
	return apiConfig{URL: c.URL, APIKeyEnv: c.APIKeyEnv, Broker: common.HexToAddress(c.Broker)}
}
func parseConfig(node yaml.Node) (config, error) {
	var cfg config
	if err := solver.DecodeStrict(node, &cfg); err != nil {
		return config{}, err
	}
	cfg.Mode = parse.OrDefault(cfg.Mode, "simulate")
	if cfg.Mode != "simulate" && cfg.Mode != "send" {
		return config{}, errors.Errorf("threef-merkle mode %q must be send or simulate", cfg.Mode)
	}
	executor, err := parse.NonZeroAddress(cfg.Executor, "executor")
	if err != nil {
		return config{}, err
	}
	cfg.Executor = executor.Hex()
	policy, err := parse.NonZeroAddress(cfg.Policy, "policy")
	if err != nil {
		return config{}, err
	}
	cfg.Policy = policy.Hex()
	broker, err := parse.NonZeroAddress(cfg.Broker, "broker")
	if err != nil {
		return config{}, err
	}
	cfg.Broker = broker.Hex()
	if cfg.offerExpiryBuffer, err = parse.Duration(cfg.OfferExpiryBuffer, defaultOfferExpiryBuffer, "offerExpiryBuffer"); err != nil {
		return config{}, err
	}
	if err := permissions.ValidateURL(cfg.Curator.URL); err != nil {
		return config{}, err
	}
	if err := validateAPIConfig(cfg.apiConfig()); err != nil {
		return config{}, err
	}
	if err := validateChains(&cfg); err != nil {
		return config{}, err
	}
	if cfg.Mode == "send" && len(cfg.Chains) > 0 && !filepath.IsAbs(cfg.BridgeReservationsFile) {
		return config{}, errors.New("bridgeReservationsFile must be an absolute path for remote send mode")
	}
	return cfg, nil
}
