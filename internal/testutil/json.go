package testutil

import (
	"encoding/json"
	"net/http"
	"testing"
)

// WriteJSON reports encoding and write failures from test server handlers.
func WriteJSON(t *testing.T, w http.ResponseWriter, body any) {
	t.Helper()
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Errorf("write JSON response: %v", err)
	}
}
