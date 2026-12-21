package api

import (
	"net/http"
	"testing"
)

// A session move's two routes are mounted at /api/v2 alone and take no request key: the
// person-wide cache could replay one session's reservation, or the watch's consume, to another
// caller under the same key, and a consume replayed would serve a reservation twice.
func TestSessionMoveRoutesKeepOutOfTheResponseCache(t *testing.T) {
	wanted := map[string]bool{
		"/api/v2/session-moves":         false,
		"/api/v2/session-moves/consume": false,
	}
	for _, route := range (&server{}).routes() {
		if _, wantedRoute := wanted[route.Pattern]; wantedRoute && route.Method == http.MethodPost && route.Version == apiV2 {
			wanted[route.Pattern] = true
			if keyedMethod(route) {
				t.Errorf("POST %s would use the person-wide request key cache", route.Pattern)
			}
		}
	}
	for path, found := range wanted {
		if !found {
			t.Errorf("POST %s is not mounted", path)
		}
	}
}
