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
				bodies: []listenerwire.SubscribeRequest{registrationFieldsOf("ses-1", []string{"a"}, false)}, relay: newRelaySessions(1, 1, false)}
			err := r.register(t.Context(), 0, c.tries)
			if (err == nil) != c.registered || sent != c.sent {
				t.Errorf("a listener that answers %d once took %d registrations and gave %v, want %d and registered %t", c.status, sent, err, c.sent, c.registered)
			}
		})
	}
}

func TestARegisteredSessionTakesTheMessagesTheRunSendsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		mentionFrac float64
		want        []string
	}{
		{"a run without mentions", 0, []string{messageDelivery}},
		{"a run with mentions", 0.5, []string{messageDelivery, mentionDelivery}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var sent listenerwire.SubscribeRequest
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
					t.Errorf("decode the registration: %v", err)
				}
				_, _ = w.Write([]byte(`{}`))
			}))
			defer listener.Close()
			st := &step{lg: log.New(io.Discard, "", 0), ids: []string{"ses-1"}, cfg: runConfig{ep: endpoints{listener: listener.URL}, mentionFrac: c.mentionFrac}}
			st.registerSessions(t.Context(), &natsSessions{relay: newRelaySessions(1, 1, false)})
			if !slices.Equal(sent.Capabilities, c.want) {
				t.Errorf("the session registers with the delivery modes %q, want %q: the listener refuses it a message of any other mode", sent.Capabilities, c.want)
			}
		})
	}
}
