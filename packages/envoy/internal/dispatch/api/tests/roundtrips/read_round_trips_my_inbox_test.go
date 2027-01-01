//go:build testhooks

package roundtrips_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveInbox "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/inbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox"
)

//nolint:paralleltest // it clones the corpus templates that the round-trip tests make.
func TestMyInboxTakesAsManyRoundTripsForManyItemsAsForOne(t *testing.T) {
	const target = "/api/v2/me/inbox?waiting_on=anyone"
	taken := map[int]int{}
	for _, n := range []int{1, roundTripItems} {
		t.Run(fmt.Sprintf("n=%d", n), func(t *testing.T) {
			database, _ := openRoundTripCorpus(t, n)
			rig := testserver.NewReadWireRig(t, database, 2, testserver.TestServerOptions{})
			served := rig.Handler
			rig.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				served.ServeHTTP(w, r.WithContext(inbox.WithImportFirst(r.Context())))
			})
			response, read := rig.Request(t, target, true)
			apitest.RequireTaken(t, "read my Inbox", response, http.StatusOK)
			body := apitest.DecodeBody[apiMoveInbox.MeInboxForTest](t, response)
			if len(body.Items) < n || body.Total == nil || *body.Total != len(body.Items) {
				t.Fatalf("GET %s listed %d items of the total %v, want all of at least %d", target, len(body.Items), body.Total, n)
			}
			for _, trip := range read.Trips {
				if len(trip.Statements) != 0 {
					taken[n]++
				}
			}
			t.Logf("%d items in %d round trips", len(body.Items), taken[n])
		})
	}
	if taken[1] == 0 || taken[roundTripItems] != taken[1] {
		t.Errorf("GET %s took %d round trips over the corpus of %d items, want the %d that it took over one", target, taken[roundTripItems], roundTripItems, taken[1])
	}
}
