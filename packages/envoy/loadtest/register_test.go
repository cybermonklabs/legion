package main

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

func TestARegistrationThatTheListenerAsksForAgainIsSentAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		status     int
		tries      int
		registered bool
		sent       int
	}{
		{"a slow bus, the first pass", http.StatusServiceUnavailable, registrationTries, true, 2},
		{"a slow bus, one try alone", http.StatusServiceUnavailable, 1, false, 1},
		{"a refusal of the registration itself", http.StatusForbidden, registrationTries, false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			sent := 0
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				if sent++; sent == 1 {
					http.Error(w, `{"error":"register again"}`, c.status)
					return
				}
				_, _ = w.Write([]byte(`{}`))
			}))
			defer listener.Close()
			r := &registrar{listener: &listenerclient.Client{URL: listener.URL, HTTP: listener.Client()},
				bodies: []listenerwire.SubscribeRequest{registrationFieldsOf("ses-1", []string{"a"}, false)}, relay: newRelaySessions(1, 1, false)}
			err := r.register(t.Context(), 0, c.tries)
			if (err == nil) != c.registered || sent != c.sent {
				t.Errorf("a listener that answers %d once took %d registrations and gave %v, want %d and registered %t", c.status, sent, err, c.sent, c.registered)
			}
		})
	}
}
