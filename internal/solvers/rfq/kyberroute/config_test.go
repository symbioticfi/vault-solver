package kyberroute

import (
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
)

func TestConfigValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		match  string
		change func(*Config)
	}{
		{"missing auto", "autoSlippageBps 0", func(c *Config) { c.Pairs[0].AutoSlippageBps = 0 }},
		{"auto exceeds max", "autoSlippageBps 501", func(c *Config) { c.Pairs[0].AutoSlippageBps = 501 }},
		{"conflicting auto", "conflicting autoSlippageBps", func(c *Config) {
			other := c.Pairs[0]
			other.TokenIn = "0x1234000000000000000000000000000000000001"
			other.AutoSlippageBps++
			c.Pairs = append(c.Pairs, other)
		}},
		{"router alias", "must differ", func(c *Config) { c.SwapExecutor = c.Router }},
		{"native asset", "native asset sentinel", func(c *Config) { c.Pairs[0].TokenOut = "0xeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee" }},
		{"invalid timeout", "must be positive and below", func(c *Config) { c.TimeoutMS = c.RouteTTLMS }},
		{"no gateway key name", "production gateway requires apiKeyEnv", func(c *Config) { c.URL = "https://api.kyberswap.com/swap" }},
		{"no configured key", "is empty", func(c *Config) { c.APIKeyEnv = "KYBER_TEST_UNSET" }},
		{"insecure key", "requires HTTPS", func(c *Config) { c.URL, c.APIKeyEnv = "http://example.com", "KYBER_TEST_UNSET" }},
		{"credential URL", "without credentials", func(c *Config) { c.URL = "https://user:pass@example.com" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("KYBER_TEST_UNSET", "")
			cfg := testConfig("https://example.com/swap")
			tc.change(cfg)
			if _, err := New(cfg, common.HexToAddress(executorTest), ethereumMainnet); err == nil || !strings.Contains(err.Error(), tc.match) {
				t.Fatalf("error = %v, want %q", err, tc.match)
			}
		})
	}
	client := testClient(t, "https://example.com/swap")
	settlement, ok := client.Settlement(common.HexToAddress(rwaTest), common.HexToAddress(usdtTest))
	if !ok || settlement != common.HexToAddress(usdcTest) || client.Provider() != "kyberswap" {
		t.Fatalf("settlement and provider = %s, %t, %s", settlement, ok, client.Provider())
	}
}
