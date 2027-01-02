package envoy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
)

func TestAnIdentityTokenTheListenerCouldNotCheckIsNoRefusal(t *testing.T) {
	t.Parallel()
	for _, keysServed := range []bool{true, false} {
		name := "the issuer's key set cannot be read: the send is answered 503 and makes no copy"
		if keysServed {
			name = "control: the keys are served: the send reaches its session"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tag := fmt.Sprintf("served-%t", keysServed)
			var options []listenerservertest.Option
			if !keysServed {
				options = append(options, listenerservertest.WithKeysFailing(http.StatusServiceUnavailable))
			}
			server := listenerservertest.Start(t, options...)
			var statusesMu sync.Mutex
			var statuses []int
			listener := throughProxy(t, server, func(r *http.Request, _ string, answer *httptest.ResponseRecorder) {
				if r.URL.Path == "/v1/messages/send" {
					statusesMu.Lock()
					statuses = append(statuses, answer.Code)
					statusesMu.Unlock()
				}
			})
			tries := clocktest.New(time.Now())
			tries.MoveAtEachArm(t)
			client := New(listener, WithAccountTokenFile(server.AccountTokenFile(t)), WithToken(listenerservertest.SharedToken),
				WithClock(tries), WithCallDeadline(clock.DeadlineAt(time.Time{}, false)))

			a := server.Register(t, "ses_issuer_a_"+tag, "A", "aside", "btw", "steer")
			text := "issuer message " + tag
			result, err := client.Send(testwait.Context(t), SendInput{
				TargetSession: a.ID, Message: text, Payload: json.RawMessage(`{}`),
				IdempotencyKey: "issuer-" + tag,
			})

			if keysServed {
				if err != nil || result.EnvelopeID == "" {
					t.Fatalf("control: the send = %+v, %v; want it stored", result, err)
				}
				if frames := a.Heard(t, []string{text})[text]; len(frames) != 1 {
					t.Fatalf("control: the session received %d copies (%v), want one", len(frames), frames)
				}
				return
			}
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("the send while the key set cannot be read = %+v, %v; want unavailable, to be retried", result, err)
			}
			statusesMu.Lock()
			answers := slices.Clone(statuses)
			statusesMu.Unlock()
			if len(answers) < 2 || slices.ContainsFunc(answers, func(status int) bool { return status != http.StatusServiceUnavailable }) {
				t.Fatalf("the listener answered the sends %v; want at least two, each a 503", answers)
			}
			if stored := server.StoredForSession(t, a.ID, text); stored != 0 {
				t.Fatalf("the stream holds %d copies of a send the listener could not check, want none", stored)
			}
		})
	}
}
