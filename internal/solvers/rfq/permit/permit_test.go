package permit

import (
	"bytes"
	"context"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/symbioticfi/vault-solver/internal/chain"
)

type multicallFunc func(context.Context, []chain.Call) ([]chain.CallResult, error)

func (f multicallFunc) Multicall(ctx context.Context, calls []chain.Call) ([]chain.CallResult, error) {
	return f(ctx, calls)
}

func TestInitializeRequiresCapabilitySpenderAndKeeper(t *testing.T) {
	filler, reactor, caller := common.HexToAddress("0x11"), common.HexToAddress("0x12"), common.HexToAddress("0x13")
	for _, test := range []struct {
		name     string
		enabled  bool
		explicit bool
		want     string
	}{
		{"authorized", true, true, ""},
		{"legacy", false, false, ""},
		{"legacy enabled", true, false, "supportsPreCalls reverted"},
		{"opt out", false, true, ""},
		{"disabled by contract", true, false, "supportsPreCalls to be true"},
		{"bad response", false, false, "returned 1 bytes"},
		{"bad revert", false, false, "supportsPreCalls reverted"},
		{"rpc error", false, false, "probe executor"},
		{"wrong spender", true, false, "differs from configured"},
		{"zero spender", true, false, "invalid REACTOR"},
		{"missing caller", true, false, "not authorized"},
	} {
		t.Run(test.name, func(t *testing.T) {
			mock := multicallFunc(func(_ context.Context, calls []chain.Call) ([]chain.CallResult, error) {
				responses := make([]chain.CallResult, len(calls))
				checks := []struct {
					data   []byte
					answer common.Address
				}{
					{executorBinding.PackSupportsPreCalls(), common.HexToAddress("0x1")},
					{executorBinding.PackREACTOR(), reactor},
					{executorBinding.PackCallers(big.NewInt(0)), filler},
					{executorBinding.PackCallers(big.NewInt(1)), caller},
				}
				if !test.enabled {
					checks = checks[:1]
					if len(calls) != 1 {
						t.Fatal("disabled solver should only check callback mode")
					}
				}
				for i, expected := range checks {
					if !calls[i].AllowFailure || calls[i].Target != filler || !bytes.Equal(calls[i].Data, expected.data) {
						t.Fatalf("wrong call %d", i)
					}
					responses[i] = chain.CallResult{Success: true, ReturnData: common.LeftPadBytes(expected.answer.Bytes(), 32)}
				}
				switch test.name {
				case "legacy", "legacy enabled":
					responses[0] = chain.CallResult{}
				case "disabled by contract":
					responses[0].ReturnData = make([]byte, 32)
				case "bad response":
					responses[0].ReturnData = []byte{1}
				case "bad revert":
					responses[0] = chain.CallResult{ReturnData: []byte{1}}
				case "rpc error":
					return nil, context.DeadlineExceeded
				case "wrong spender":
					responses[1].ReturnData = common.LeftPadBytes(caller.Bytes(), 32)
				case "zero spender":
					responses[1].ReturnData = make([]byte, 32)
				case "missing caller":
					responses[3] = chain.CallResult{}
				}
				return responses, nil
			})
			c := &Client{configured: reactor, filler: filler, caller: caller, chain: mock}
			if test.enabled {
				c.api = newAPI("http://localhost")
			}
			explicit, err := c.Initialize(t.Context())
			if explicit != test.explicit || (test.want == "" && err != nil) || (test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want))) {
				t.Fatalf("explicit %t, got %v want %s", explicit, err, test.want)
			}
			if (c.reactor == reactor) != (test.enabled && test.explicit) {
				t.Fatal("executor spender was not bound to a verified keeper and reactor")
			}
		})
	}
}

func TestSignatureMustBeCanonical(t *testing.T) {
	raw := strings.Repeat("01", 64)
	for _, value := range []string{"", "0x", "0X" + raw + "1b", "0x" + raw + "0", "0x" + raw + "01", "0x" + raw + "1d", "0x" + raw + "1c00", "0x" + strings.Repeat("xx", 64) + "1c", "0x" + strings.Repeat("ff", 64) + "1c", "0x" + strings.Repeat("00", 64) + "1c"} {
		if _, err := parseSignature(common.HexToAddress("1"), value); err == nil {
			t.Fatal("accepted a malformed permit")
		}
	}
	for _, v := range []string{"1b", "1c"} {
		if _, err := parseSignature(common.HexToAddress("1"), "0x"+raw+v); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResolveRequiresPrivateSuccessfulResponse(t *testing.T) {
	const id = "22222222-2222-4222-8222-222222222222"
	filler := common.HexToAddress("0x888")
	for _, test := range []struct {
		name   string
		status int
		body   string
	}{
		{"unknown order", 404, `{"message":"sensitive"}`},
		{"server error", 500, `{"error":"sensitive"}`},
		{"malformed", 200, `{"permitSignature":"sensitive"}`},
		{"empty", 200, `{}`},
		{"wrong type", 200, `{"permitSignature":{"sensitive":true}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.URL.Path != "/api-internal/v1/orders/"+id+"/permit" || req.URL.Query().Get("filler") != filler.Hex() {
					t.Error("wrong private permit request")
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			r := &Client{api: newAPI(server.URL), filler: filler, reactor: common.HexToAddress("9")}
			auth, err := r.Resolve(t.Context(), id, true)
			if auth != nil || err == nil || strings.Contains(err.Error(), "sensitive") {
				t.Fatal("unusable permit accepted or leaked")
			}
		})
	}
}
