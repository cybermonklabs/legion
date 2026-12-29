package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type registeredTopics struct {
	mu   sync.Mutex
	held map[string][]string
}

func (l *registeredTopics) RoundTrip(r *http.Request) (*http.Response, error) {
	var body listenerwire.SubscribeRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held[body.SessionID] = body.Topics
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
}

func (l *registeredTopics) of(id string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held[id]
}

// TestASessionTheListenerLostRegistersAgainWithinOneHeartbeat: a heartbeat is a whole registration, so a
// listener that lost a session and its topics holds both again one heartbeat later.
func TestASessionTheListenerLostRegistersAgainWithinOneHeartbeat(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		listener := &registeredTopics{held: map[string][]string{}}
		st := &step{ids: []string{"ses-1", "ses-2"}, lg: log.New(io.Discard, "", 0)}
		reg := &registrar{listener: &listenerclient.Client{URL: "http://listener", HTTP: &http.Client{Transport: listener}},
			relay: newRelaySessions(len(st.ids), 1, false)}
		for _, id := range st.ids {
			reg.bodies = append(reg.bodies, registrationFieldsOf(id, []string{"topic." + id}, false))
		}
		ctx, stop := context.WithCancel(t.Context())
		st.startHeartbeat(ctx, reg)
		time.Sleep(contracts.SessionHeartbeat)
		synctest.Wait()

		listener.mu.Lock()
		clear(listener.held)
		listener.mu.Unlock()
		time.Sleep(contracts.SessionHeartbeat)
		synctest.Wait()
		for _, id := range st.ids {
			if got, want := listener.of(id), []string{"topic." + id}; !slices.Equal(got, want) {
				t.Errorf("one heartbeat after the listener lost %s it holds the topics %q, want %q", id, got, want)
			}
		}
		stop()
		synctest.Wait()
	})
}
