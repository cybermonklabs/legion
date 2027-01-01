package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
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
				bodies: []listenerwire.SubscribeRequest{registrationFieldsOf("ses-1", []string{"a"})}, relay: newRelaySessions(1, 1, false)}
			err := r.register(t.Context(), 0, c.tries)
			if (err == nil) != c.registered || sent != c.sent {
				t.Errorf("a listener that answers %d once took %d registrations and gave %v, want %d and registered %t", c.status, sent, err, c.sent, c.registered)
			}
		})
	}
}

func TestARegisteredSessionTakesEachModeThatTheRunSendsItAMessageIn(t *testing.T) {
	t.Parallel()
	var sent listenerwire.SubscribeRequest
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Errorf("decode the registration: %v", err)
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer listener.Close()
	st := &step{lg: log.New(io.Discard, "", 0), ids: []string{"ses-1"}, cfg: runConfig{ep: endpoints{listener: listener.URL}}}
	st.registerSessions(t.Context(), &natsSessions{relay: newRelaySessions(1, 1, false)})
	for _, mode := range []string{messageDelivery, mentionDelivery, "aside"} {
		if !slices.Contains(sent.Capabilities, mode) {
			t.Errorf("the session registers with the delivery modes %q, without %q: Dispatch refuses it a message of that mode", sent.Capabilities, mode)
		}
	}
}
