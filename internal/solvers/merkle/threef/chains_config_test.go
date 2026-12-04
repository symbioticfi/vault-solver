package threef

import (
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
)

const validChains = `attestationUrl: https://iris-api.circle.com
chains:
  - chainId: 8453
    rpcUrl: https://base.example.invalid/key
    manager: "0x00000000000000000000000000000000000000a1"
    policy: "0x00000000000000000000000000000000000000a2"
    fundExecutor: "0x00000000000000000000000000000000000000a3"
    mintExecutor: "0x00000000000000000000000000000000000000a4"
    apiKeyEnv: THREEF_BASE_API_KEY
    maxFeeGwei: 0.5
`

const secondChain = `  - chainId: 10
    rpcUrl: https://op.example.invalid
    manager: "0x00000000000000000000000000000000000000b1"
    policy: "0x00000000000000000000000000000000000000b2"
    fundExecutor: "0x00000000000000000000000000000000000000b3"
    mintExecutor: "0x00000000000000000000000000000000000000b4"
    apiKeyEnv: THREEF_OP_API_KEY
    maxFeeGwei: 0.25
`

func TestChainsConfigDefaultsAndRoute(t *testing.T) {
	cfg, err := parseConfig(configNode(t, validConfig))
	if err != nil || len(cfg.Chains) != 0 {
		t.Fatalf("no chains: %+v err %v", cfg.Chains, err)
	}
	cfg, err = parseConfig(configNode(t, validConfig+validChains+"    confirmations: 4\n    bridgeCutoff: 35m\n"+secondChain))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Chains) != 2 {
		t.Fatalf("chains = %+v", cfg.Chains)
	}
	first, second := cfg.Chains[0], cfg.Chains[1]
	if first.bridgeCutoff != 35*time.Minute || first.burnScanWindow != 7*24*time.Hour || first.depositScanWindow != 3*time.Hour || first.Confirmations != 4 || first.MaxFeeGwei != 0.5 {
		t.Fatalf("first chain = %+v", first)
	}
	if second.Confirmations != defaultChainConfirmations || second.bridgeCutoff != 30*time.Minute {
		t.Fatalf("second chain defaults = %+v", second)
	}
	// A chain has its own key. Without its own broker it uses the solver's.
	if api := second.apiConfig(cfg); api.APIKeyEnv != "THREEF_OP_API_KEY" || api.Broker != cfg.apiConfig().Broker || api.ChainID != 10 {
		t.Fatalf("chain key or solver broker not used: %+v", api)
	}
	second.Broker = "0x00000000000000000000000000000000000000b1"
	if api := second.apiConfig(cfg); api.Broker != common.HexToAddress(second.Broker) {
		t.Fatalf("chain broker not used: %+v", api)
	}
	if api := first.apiConfig(cfg); api.ChainID != 8453 || api.APIKeyEnv != "THREEF_BASE_API_KEY" || api.URL != cfg.URL || api.Broker != cfg.apiConfig().Broker {
		t.Fatalf("api config = %+v", api)
	}
}

func TestChainsConfigValidation(t *testing.T) {
	both := validChains + secondChain
	for name, tc := range map[string]struct{ old, replacement, want string }{
		"rpc scheme":             {"https://base.example.invalid/key", "ftp://base.example.invalid", "chains[8453].rpcUrl"},
		"missing chain id":       {"  - chainId: 8453\n    rpcUrl", "  - rpcUrl", "chainId is required"},
		"chain twice":            {"chainId: 10", "chainId: 8453", "chain 8453 is configured twice"},
		"zero manager":           {"00000000000000000000000000000000000000a1", "0000000000000000000000000000000000000000", "chains[8453].manager"},
		"malformed policy":       {`"0x00000000000000000000000000000000000000a2"`, "bad", "chains[8453].policy"},
		"shared executors":       {"00000000000000000000000000000000000000a4", "00000000000000000000000000000000000000a3", "chains[8453].mintExecutor"},
		"ethereum executor":      {"00000000000000000000000000000000000000a3", "0000000000000000000000000000000000000010", "chains[8453].fundExecutor"},
		"executor across chains": {"00000000000000000000000000000000000000b3", "00000000000000000000000000000000000000a3", "chains[10].fundExecutor"},
		"key name":               {"THREEF_BASE_API_KEY", "not-a-name", "chains[8453].apiKeyEnv"},
		"attestation path":       {"https://iris-api.circle.com", "https://iris-api.circle.com/v2", "attestationUrl"},
		"attestation missing":    {"attestationUrl: https://iris-api.circle.com\n", "", "attestationUrl"},
		"cutoff":                 {"    apiKeyEnv: THREEF_BASE_API_KEY\n", "    apiKeyEnv: THREEF_BASE_API_KEY\n    bridgeCutoff: soon\n", "chains[8453].bridgeCutoff"},
		"unknown field":          {"    apiKeyEnv: THREEF_BASE_API_KEY\n", "    apiKeyEnv: THREEF_BASE_API_KEY\n    relayGasLimit: 1\n", "relayGasLimit"},
		"no key":                 {"    apiKeyEnv: THREEF_BASE_API_KEY\n", "", "chains[8453].apiKeyEnv"},
		"malformed broker":       {"    apiKeyEnv: THREEF_BASE_API_KEY\n", "    apiKeyEnv: THREEF_BASE_API_KEY\n    broker: nope\n", "chains[8453].broker"},
		"no fee cap":             {"    maxFeeGwei: 0.5\n", "", "chains[8453].maxFeeGwei"},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(both, tc.old) {
				t.Fatalf("fixture has no %q", tc.old)
			}
			_, err := parseConfig(configNode(t, validConfig+strings.Replace(both, tc.old, tc.replacement, 1)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to name %s", err, tc.want)
			}
		})
	}
	if _, err := parseConfig(configNode(t, validConfig+"attestationUrl: https://iris-api.circle.com\n")); err == nil {
		t.Fatal("attestationUrl without chains accepted")
	}
}

func TestSendChainsRequirePersistentReservations(t *testing.T) {
	send := strings.Replace(validConfig, "mode: simulate", "mode: send", 1)
	for name, line := range map[string]string{"omitted": "", "relative": "bridgeReservationsFile: state/3f.json\n", "absolute": "bridgeReservationsFile: /state/3f.json\n"} {
		t.Run(name, func(t *testing.T) {
			_, err := parseConfig(configNode(t, send+line+validChains))
			if name == "absolute" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "bridgeReservationsFile") {
				t.Fatalf("missing reservation file validation: %v", err)
			}
		})
	}
}
