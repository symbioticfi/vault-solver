package bridgefacilitator

import (
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"

	"github.com/symbioticfi/vault-solver/internal/observability"
)

// A hydrate pass with no new targets lists nothing, so it must not end the listing streak that the
// full reconcile keeps failing; otherwise a listOffers outage never escalates.
func TestOfferListingStreakSurvivesAnEmptyHydrate(t *testing.T) {
	adapter := common.Address{0xAA}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	defer api.Close()

	var lines []string
	s := &Solver{
		api:    newAPIClient(api.URL, fakeSigner{}, big.NewInt(1), time.Second, logr.Discard()),
		log:    funcr.NewJSON(func(entry string) { lines = append(lines, entry) }, funcr.Options{}),
		offers: newOfferTracker(),
		links:  observability.NewSpanLinks(),
	}
	ctx := solverContext(t, s)
	for range 2 {
		s.reconcileOffers(ctx, nil) // refreshTargetsAndHydrate with no added targets
		s.reconcileOffers(ctx, []Target{{Adapter: adapter}})
	}

	var failures []string
	for _, line := range lines {
		if strings.Contains(line, "reconcile offers: list offers") {
			failures = append(failures, line)
		}
	}
	if len(failures) != 2 || !strings.Contains(failures[1], `"failures":2`) {
		t.Fatalf("listing failures = %v, want the second one to continue the streak", failures)
	}
}
