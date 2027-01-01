//go:build testhooks

package roundtrips_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

//nolint:paralleltest // it clones the corpus templates that the round-trip tests make.
func TestAnAuthorFilterAddsNoRoundTrip(t *testing.T) {
	database, corpus := openRoundTripCorpus(t, 1)
	rig := testserver.NewReadWireRig(t, database, 2, testserver.TestServerOptions{})
	trips := func(t *testing.T, target string) int {
		t.Helper()
		taken := 0
		for range 2 {
			response, read := rig.Request(t, target, true)
			apitest.RequireTaken(t, "read "+target, response, http.StatusOK)
			taken = 0
			for _, trip := range read.Trips {
				if len(trip.Statements) != 0 {
					taken++
				}
			}
		}
		return taken
	}
	author, _ := apitest.SessionActor()["id"].(string)
	for _, list := range []string{
		"/api/v1/issues/{key}/asks?order=activity", "/api/v2/issues/{key}/ask-threads?limit=50",
		"/api/v1/issues/{key}/comments?order=activity", "/api/v2/issues/{key}/comment-threads?limit=50",
		"/api/v1/issues/{key}/messages?order=activity", "/api/v2/issues/{key}/message-threads?limit=50",
	} {
		t.Run(list, func(t *testing.T) {
			target := strings.Replace(list, "{key}", corpus.issue, 1)
			if every, filtered := trips(t, target), trips(t, target+"&author="+author); filtered > every {
				t.Errorf("the list takes %d round trips with an author and %d without one", filtered, every)
			} else {
				t.Logf("%d round trips with an author, %d without one", filtered, every)
			}
		})
	}
}
