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
		{"bad response", "decode executor REACTOR"},
		{"rpc error", "probe executor"},
		{"wrong spender", "differs from configured"},
		{"zero spender", "invalid REACTOR"},
		{"missing caller", "not authorized"},
	} {
		t.Run(test.name, func(t *testing.T) {
			mock := multicallFunc(func(_ context.Context, calls []chain.Call) ([]chain.CallResult, error) {
				responses := make([]chain.CallResult, len(calls))
				if len(calls) < 4 || !calls[0].AllowFailure || calls[0].Target != filler ||
					!bytes.HasPrefix(calls[0].Data, []byte{0x07, 0xa3, 0xff, 0x9f}) {
					t.Fatal("expected an unprivileged fillWithPermit probe")
				}
				if _, err := executorBinding.GetABI().Methods["fillWithPermit"].Inputs.Unpack(calls[0].Data[4:]); err != nil {
					t.Fatal(err)
				}
				responses[0].ReturnData = executor.ExecutorNotCallerErrorID().Bytes()[:4]
				checks := []struct {
					data   []byte
					answer common.Address
				}{
					{executorBinding.PackREACTOR(), reactor},
					{executorBinding.PackCallers(big.NewInt(0)), filler},
					{executorBinding.PackCallers(big.NewInt(1)), caller},
				}
				for i, expected := range checks {
					call := calls[i+1]
					if !call.AllowFailure || call.Target != filler || !bytes.Equal(call.Data, expected.data) {
						t.Fatalf("wrong call %d", i+1)
					}
					responses[i+1] = chain.CallResult{Success: true, ReturnData: common.LeftPadBytes(expected.answer.Bytes(), 32)}
				}
				switch test.name {
				case "legacy":
					responses[0] = chain.CallResult{}
				case "accepted":
					responses[0].Success = true
				case "bad revert":
					responses[0].ReturnData = []byte{1}
				case "bad response":
					responses[1].ReturnData = []byte{1}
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
		{"missing value", 200, `{"permitSignature":""}`},
		{"null response", 200, `null`},
		{"redirect", 302, `{"permitSignature":null}`},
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
			r := &Client{api: newAPI(server.URL), filler: filler, verified: true}
			auth, err := r.Resolve(t.Context(), id)
			if auth != nil || err == nil || strings.Contains(err.Error(), "sensitive") {
				t.Fatal("unusable permit accepted or leaked")
			}
		})
	}
}
