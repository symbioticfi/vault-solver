package threef

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAttestationClient(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		wantMessages int
		wantComplete bool
		wantErr      bool
	}{
		// Bodies follow Circle's live responses.
		{"attested", 200, `{"messages":[{"message":"` + realMessage + `","attestation":"0x01","eventNonce":"` + realNonce.Hex() + `","cctpVersion":2,"status":"complete","decodedMessage":null}],"sourceTxHash":"` + realBurnTx.Hex() + `"}`, 1, true, false},
		{"pending", 200, `{"messages":[{"message":"0x","attestation":"PENDING","eventNonce":"0x","cctpVersion":2,"status":"pending_confirmations","decodedMessage":null}]}`, 1, false, false},
		{"unknown transaction", 404, `{"error":"Message not found for provided parameters"}`, 0, false, false},
		{"server error is not unknown", 500, `{"error":"boom"}`, 0, false, true},
		{"rate limited is not unknown", 429, `{}`, 0, false, true},
		{"complete without a decodable message", 200, `{"messages":[{"message":"oops","attestation":"0x01","status":"complete"}]}`, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v2/messages/0" || r.URL.Query().Get("transactionHash") != realBurnTx.Hex() {
					t.Errorf("request = %s?%s", r.URL.Path, r.URL.RawQuery)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(server.Close)
			client, err := newAttestationClient(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			messages, err := client.Messages(t.Context(), 0, realBurnTx)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if len(messages) != tc.wantMessages || tc.wantMessages == 1 && messages[0].Complete != tc.wantComplete {
				t.Fatalf("messages = %+v", messages)
			}
		})
	}
	if _, err := newAttestationClient("https://iris-api.circle.com/v2"); err == nil {
		t.Fatal("origin with a path accepted")
	}
}
