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
	"github.com/symbioticfi/vault-solver/api/bindings/rfq/executor"
	"github.com/symbioticfi/vault-solver/internal/chain"
)

type multicallFunc func(context.Context, []chain.Call) ([]chain.CallResult, error)

func (f multicallFunc) Multicall(ctx context.Context, calls []chain.Call) ([]chain.CallResult, error) {
	return f(ctx, calls)
}

func TestInitializeRequiresPermitEntrypointSpenderAndKeeper(t *testing.T) {
	filler, reactor, caller := common.HexToAddress("0x11"), common.HexToAddress("0x12"), common.HexToAddress("0x13")
	for _, test := range []struct {
		name, want string
	}{
		{"authorized", ""},
		{"legacy", "expected NotCaller"},
		{"accepted", "accepted fillWithPermit"},
		{"bad revert", "expected NotCaller"},
		{"exact only", "fillWithFullPermit expected NotCaller"},
		{"full accepted", "accepted fillWithFullPermit"},
		{"bad full revert", "fillWithFullPermit expected NotCaller"},
		{"short multicall", "results for"},
		{"bad response", "decode executor REACTOR"},
		{"rpc error", "probe executor"},
		{"wrong spender", "differs from configured"},
		{"zero spender", "invalid REACTOR"},
		{"missing caller", "not authorized"},
	} {
		t.Run(test.name, func(t *testing.T) {
			mock := multicallFunc(func(_ context.Context, calls []chain.Call) ([]chain.CallResult, error) {
				responses := make([]chain.CallResult, len(calls))
				if len(calls) != 259 {
					t.Fatalf("expected two permit probes, Reactor and 256 callers, got %d checks", len(calls))
				}
				for i, probe := range []struct {
					method   string
					selector []byte
				}{
					{"fillWithPermit", []byte{0x07, 0xa3, 0xff, 0x9f}},
					{"fillWithFullPermit", []byte{0x99, 0x95, 0x0a, 0x04}},
				} {
					if !calls[i].AllowFailure || calls[i].Target != filler || !bytes.HasPrefix(calls[i].Data, probe.selector) {
						t.Fatalf("expected an unprivileged %s probe", probe.method)
					}
					if _, err := executorBinding.GetABI().Methods[probe.method].Inputs.Unpack(calls[i].Data[4:]); err != nil {
						t.Fatal(err)
					}
					responses[i].ReturnData = executor.ExecutorNotCallerErrorID().Bytes()[:4]
				}
				checks := []struct {
					data   []byte
					answer common.Address
				}{
					{executorBinding.PackREACTOR(), reactor},
					{executorBinding.PackCallers(big.NewInt(0)), filler},
					{executorBinding.PackCallers(big.NewInt(1)), caller},
				}
				for i, expected := range checks {
					call := calls[i+2]
					if !call.AllowFailure || call.Target != filler || !bytes.Equal(call.Data, expected.data) {
						t.Fatalf("wrong call %d", i+2)
					}
					responses[i+2] = chain.CallResult{Success: true, ReturnData: common.LeftPadBytes(expected.answer.Bytes(), 32)}
				}
				switch test.name {
				case "legacy":
					responses[0] = chain.CallResult{}
				case "accepted":
					responses[0].Success = true
				case "bad revert":
					responses[0].ReturnData = []byte{1}
				case "exact only":
					responses[1] = chain.CallResult{}
				case "full accepted":
					responses[1].Success = true
				case "bad full revert":
					responses[1].ReturnData = []byte{1}
				case "short multicall":
					return responses[:2], nil
				case "bad response":
					responses[2].ReturnData = []byte{1}
				case "rpc error":
					return nil, context.DeadlineExceeded
				case "wrong spender":
					responses[2].ReturnData = common.LeftPadBytes(caller.Bytes(), 32)
				case "zero spender":
					responses[2].ReturnData = make([]byte, 32)
				case "missing caller":
					responses[4] = chain.CallResult{}
				}
				return responses, nil
			})
			c := &Client{configured: reactor, filler: filler, caller: caller, chain: mock}
			err := c.Initialize(t.Context())
			if (test.want == "" && err != nil) || (test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want))) {
				t.Fatalf("got %v want %s", err, test.want)
			}
			if c.verified != (test.want == "") {
				t.Fatal("executor spender was not bound to a verified keeper and reactor")
			}
			if !c.verified {
				if _, err := c.Resolve(t.Context(), "award"); err == nil {
					t.Fatal("unverified executor reached permit lookup")
				}
			}
		})
	}
}

func TestSignatureMustBeCanonical(t *testing.T) {
	raw := strings.Repeat("01", 64)
	for _, value := range []string{"", "0x", "0X" + raw + "1b", "0x" + raw + "0", "0x" + raw + "01", "0x" + raw + "1d", "0x" + raw + "1c00", "0x" + strings.Repeat("xx", 64) + "1c", "0x" + strings.Repeat("ff", 64) + "1c", "0x" + strings.Repeat("00", 64) + "1c"} {
		if _, err := parseSignature(value); err == nil {
			t.Fatal("accepted a malformed permit")
		}
	}
	for _, v := range []string{"1b", "1c"} {
		if _, err := parseSignature("0x" + raw + v); err != nil {
			t.Fatal(err)
		}
	}
}

func TestResolveRequiresPrivateSuccessfulResponse(t *testing.T) {
	const id = "22222222-2222-4222-8222-222222222222"
	signature := "0x" + strings.Repeat("01", 64) + "1b"
	filler := common.HexToAddress("0x888")
	for _, test := range []struct {
		name   string
		status int
		body   string
	}{
		{"unknown order", 404, `{"message":"sensitive"}`},
		{"server error", 500, `{"error":"sensitive"}`},
		{"malformed", 200, `{"permitSignature":"sensitive","permitAmount":"FULL"}`},
		{"empty", 200, `{}`},
		{"missing value", 200, `{"permitSignature":"","permitAmount":"EXACT"}`},
		{"null response", 200, `null`},
		{"redirect", 302, `{"permitSignature":null,"permitAmount":null}`},
		{"wrong type", 200, `{"permitSignature":{"sensitive":true},"permitAmount":"FULL"}`},
		{"missing signature", 200, `{"permitAmount":null}`},
		{"missing mode", 200, `{"permitSignature":null}`},
		{"signed without mode", 200, `{"permitSignature":"` + signature + `"}`},
		{"null signature", 200, `{"permitSignature":null,"permitAmount":"EXACT"}`},
		{"null mode", 200, `{"permitSignature":"` + signature + `","permitAmount":null}`},
		{"wrong mode type", 200, `{"permitSignature":"` + signature + `","permitAmount":1}`},
		{"unknown mode", 200, `{"permitSignature":"` + signature + `","permitAmount":"sensitive"}`},
		{"lowercase mode", 200, `{"permitSignature":"` + signature + `","permitAmount":"full"}`},
		{"empty mode", 200, `{"permitSignature":"` + signature + `","permitAmount":""}`},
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
			r := &Client{api: newAPI(server.URL), filler: filler, verified: true}
			auth, err := r.Resolve(t.Context(), id)
			if auth != nil || err == nil || strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), signature) {
				t.Fatal("unusable permit accepted or leaked")
			}
		})
	}
}
