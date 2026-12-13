//go:build intake_harness && unix

package harness

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/envoyload"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// moveListener is a listener's registration route that refuses its first refusals registrations
// as a listener whose consumer read failed does (503 consumer_error), takes every later one, and
// keeps each registration it was sent.
type moveListener struct {
	mu       sync.Mutex
	refusals int
	sent     []listenerwire.SubscribeRequest
}

func (l *moveListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body listenerwire.SubscribeRequest
	_ = json.NewDecoder(r.Body).Decode(&body)
	l.mu.Lock()
	l.sent = append(l.sent, body)
	refuse := l.refusals > 0
	if refuse {
		l.refusals--
	}
	l.mu.Unlock()
	if refuse {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "the session's consumer could not be read", "reason": "consumer_error"})
		return
	}
	_ = json.NewEncoder(w).Encode(listenerwire.SubscribeResponse{Delivery: &listenerwire.DeliveryAnswer{
		Mode: "consumer", Subject: bus.DeliverSubject(body.SessionID), StreamID: "stream-a", ConsumerStart: 8,
	}})
}

func (l *moveListener) registrations() []listenerwire.SubscribeRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]listenerwire.SubscribeRequest(nil), l.sent...)
}

// A move apart makes retries a listener's transient refusal and completes with the session's
// identity and resume point unchanged, each refused attempt kept in the registration transcript;
// a refusal that persists past the retry, and a move whose migration context ended, still fail.
func TestAnApartMoveRetriesATransientRefusalAndFailsAPersistentOne(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	for _, row := range []struct {
		name     string
		refusals int
		ended    bool
		wantErr  bool
		wantSent int
	}{
		{name: "two transient refusals then acceptance", refusals: 2, wantSent: 3},
		{name: "a refusal that persists", refusals: 100, wantErr: true, wantSent: 6},
		{name: "an ended migration context", ended: true, wantErr: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := &moveListener{}
			next := &moveListener{refusals: row.refusals}
			startSrv, nextSrv := httptest.NewServer(start), httptest.NewServer(next)
			t.Cleanup(startSrv.Close)
			t.Cleanup(nextSrv.Close)
			driver, err := envoyload.NewListenerSessions(envoyload.ListenerSessionsConfig{
				Connect: func(string) (*nats.Conn, error) { return nats.Connect(uri) },
				Listeners: map[string]*listenerclient.Client{
					"apart-listener-1": {URL: startSrv.URL, HTTP: startSrv.Client()},
					"apart-listener-2": {URL: nextSrv.URL, HTTP: nextSrv.Client()},
				},
				Seed: 1,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = driver.Close() })
			const id = "load-session-00000001"
			ctx := testwait.Context(t)
			if err := driver.StartSession(ctx, envoyload.SessionSpec{ID: id, Listener: "apart-listener-1", Topics: []string{"notifications.team.squad"},
				Policy: envoyload.AnswerPolicy{DoneShare: 1}, RegistrationInterval: time.Hour}); err != nil {
				t.Fatal(err)
			}
			moveCtx := ctx
			if row.ended {
				ended, cancel := context.WithCancel(ctx)
				cancel()
				moveCtx = ended
			}
			refused, err := apartMoveOne(moveCtx, driver, id, "apart-listener-2")
			if (err != nil) != row.wantErr {
				t.Fatalf("the move answered %v, want an error %v", err, row.wantErr)
			}
			sent := next.registrations()
			if len(sent) != row.wantSent {
				t.Fatalf("the next listener was sent %d registrations, want %d", len(sent), row.wantSent)
			}
			wantRefused := min(row.refusals, row.wantSent)
			if row.ended {
				wantRefused = 1
			}
			if refused != wantRefused {
				t.Fatalf("the move counted %d failed attempts, want %d", refused, wantRefused)
			}
			first := start.registrations()[0]
			for i, got := range sent {
				if got.SessionID != id || got.ClientInstanceID != first.ClientInstanceID || got.Delivery == nil || got.Delivery.Epoch != first.Delivery.Epoch {
					t.Fatalf("registration %d of the move names %s, instance %s, delivery %+v; want %s, %s and epoch %s as the start's",
						i, got.SessionID, got.ClientInstanceID, got.Delivery, id, first.ClientInstanceID, first.Delivery.Epoch)
				}
				if got.Delivery.Resume == nil || got.Delivery.Resume.Seq == nil || *got.Delivery.Resume.Seq != 7 || got.Delivery.Resume.StreamID != "stream-a" {
					t.Fatalf("registration %d of the move resumes at %+v, want stream-a at 7, the start's answer", i, got.Delivery.Resume)
				}
			}
			var refusedSeen int
			for _, rec := range driver.Registrations() {
				if rec.ListenerInstance == "apart-listener-2" && rec.Status == http.StatusServiceUnavailable {
					refusedSeen++
				}
			}
			if want := min(row.refusals, row.wantSent); refusedSeen != want {
				t.Fatalf("the registration transcript holds %d refused registrations at the next listener, want %d", refusedSeen, want)
			}
		})
	}
}
