package envoy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSendResultUnknownIsAnAnswerThatWasLost(t *testing.T) {
	t.Parallel()
	answer := func(status int, body string, length int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(length))
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	whole := func(status int, body string) http.HandlerFunc { return answer(status, body, len(body)) }
	for _, row := range []struct {
		name    string
		answers http.HandlerFunc
		unknown bool
	}{
		{"the connection closes with no answer", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, true},
		{"the connection closes inside the answer that took it", answer(http.StatusOK, `{"event_id":`, 200), true},
		{"the connection closes inside the answer that kept it", answer(http.StatusAccepted, `{"kept":`, 200), true},
		{"the listener says that it may be stored", whole(http.StatusServiceUnavailable, `{"error":"not acknowledged","code":"`+listenerwire.CodeMaybeStored+`"}`), true},
		{"the listener is not up yet", whole(http.StatusServiceUnavailable, `{"error":"service starting"}`), false},
		{"the listener refuses it", whole(http.StatusBadRequest, `{"error":"no such mode"}`), false},
		{"no listener is there", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := "http://" + testport.Refused(t)
			if row.answers != nil {
				listener := httptest.NewServer(row.answers)
				t.Cleanup(listener.Close)
				url = listener.URL
			}
			client := New(url, sendIdentity(t))
			_, sent := client.Send(context.Background(), SendInput{TargetSession: "s1", Message: "hello", IdempotencyKey: "m1:steer"})
			_, published := client.PublishToRole(context.Background(), RolePublishInput{Role: "reviewer", Post: testPublishedPost, Message: "hello", IdempotencyKey: "m1:steer"})
			for route, err := range map[string]error{"a send": sent, "a role publish": published} {
				if err == nil {
					t.Fatalf("%s answered no error", route)
				}
				if got := SendResultUnknown(err); got != row.unknown {
					t.Errorf("%s that ends in %q has an unknown result: %t, want %t", route, err, got, row.unknown)
				}
			}
		})
	}
}
