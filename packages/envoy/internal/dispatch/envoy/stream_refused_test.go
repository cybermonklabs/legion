package envoy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

const streamRefusedReason = "envoy: the message bus stream refused the message, and refuses it however often it is sent: nats: invalid operation on sealed stream"

// A stream_refused 409 is the listener's refusal, not an outage: its own words reach the sender,
// and the client makes just one request. The 503 control remains an outage.
func TestSendReadsAStreamRefusalAsTheListenersRefusal(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusConflict, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			var sends atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				sends.Add(1)
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeStreamRefused, Error: streamRefusedReason})
			}))
			defer listener.Close()
			// A send is made on Dispatch's own identity alone (Client.Send).
			_, err := New(listener.URL, sendIdentity(t)).Send(context.Background(), SendInput{TargetSession: "s1", Message: "sealed", IdempotencyKey: "sealed:send"})
			if err == nil || (status == http.StatusConflict && err.Error() != streamRefusedReason) || errors.Is(err, ErrUnavailable) != (status == http.StatusServiceUnavailable) {
				t.Fatalf("send answered %d: %v; want the 409's refusal verbatim, only the 503 an outage", status, err)
			}
			if got := sends.Load(); got != 1 {
				t.Fatalf("made %d sends, want one", got)
			}
		})
	}
}

func TestUnsubscribeReadsAStreamRefusalAsTheListenersRefusal(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusConflict, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			var sends atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/interests/unsubscribe" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				sends.Add(1)
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeStreamRefused, Error: streamRefusedReason})
			}))
			defer listener.Close()
			_, err := New(listener.URL).Unsubscribe(context.Background(), "s1", []string{"notifications.team.sealed"})
			if err == nil || (status == http.StatusConflict && err.Error() != streamRefusedReason) || errors.Is(err, ErrUnavailable) != (status == http.StatusServiceUnavailable) {
				t.Fatalf("unsubscribe answered %d: %v; want the 409's refusal verbatim, only the 503 an outage", status, err)
			}
			if got := sends.Load(); got != 1 {
				t.Fatalf("made %d unsubscribes, want one", got)
			}
		})
	}
}
