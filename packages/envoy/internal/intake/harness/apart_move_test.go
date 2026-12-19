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
			started := time.Now()
			err = apartMoveOne(moveCtx, driver, id, "apart-listener-2")
			if (err != nil) != row.wantErr {
				t.Fatalf("the move answered %v, want an error %v", err, row.wantErr)
			}
			sent := next.registrations()
			if len(sent) != row.wantSent {
				t.Fatalf("the next listener was sent %d registrations, want %d", len(sent), row.wantSent)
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
			wantRefused, wantRetried := min(row.refusals, row.wantSent), 0
			if row.refusals > 0 && !row.wantErr {
				wantRetried = 1
			}
			refused, retried := apartMoveRefusals(driver.Registrations(), "apart-listener-2", started)
			if refused != wantRefused || retried != wantRetried {
				t.Fatalf("the registration transcript reads %d refused move registrations and %d retried moves, want %d and %d", refused, retried, wantRefused, wantRetried)
			}
		})
	}
}

// A migration's refusal counts read only each session's move attempts: its registrations at the
// new listener from the move's start up to the first one taken. A refusal before the move, at
// another listener, or after the session's move was taken is not one of them.
func TestAMigrationReadsOnlyMoveAttemptsFromTheTranscript(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	at := func(seconds int) time.Time { return started.Add(time.Duration(seconds) * time.Second) }
	registrations := []envoyload.RegistrationTranscript{
		{SessionID: "a", ListenerInstance: "apart-listener-2", At: at(3), Status: http.StatusOK},
		{SessionID: "a", ListenerInstance: "apart-listener-2", At: at(1), Status: http.StatusServiceUnavailable},
		{SessionID: "a", ListenerInstance: "apart-listener-2", At: at(2), Err: "connection reset"},
		{SessionID: "a", ListenerInstance: "apart-listener-2", At: at(9), Status: http.StatusServiceUnavailable},
		{SessionID: "b", ListenerInstance: "apart-listener-2", At: at(-5), Status: http.StatusServiceUnavailable},
		{SessionID: "b", ListenerInstance: "apart-listener-1", At: at(4), Status: http.StatusServiceUnavailable},
		{SessionID: "b", ListenerInstance: "apart-listener-2", At: at(5), Status: http.StatusOK},
		{SessionID: "c", ListenerInstance: "apart-listener-2", At: at(6), Status: http.StatusServiceUnavailable},
	}
	refused, retried := apartMoveRefusals(registrations, "apart-listener-2", started)
	if refused != 3 || retried != 1 {
		t.Fatalf("the transcript reads %d refused move registrations and %d retried moves, want 3 (a twice, c once) and 1 (a)", refused, retried)
	}
}
