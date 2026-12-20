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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
)

// An identity token the listener reaches no verdict on, because its issuer's key set cannot be
// read, is answered 503 with Retry-After: 1 and the code identity_unchecked, and not 401: a 401 is
// the listener's refusal of Dispatch's identity, which Dispatch's client meets by a second try and
// then, for a call that is no send (a read, an unsubscribe), by the shared token. A send it refused
// twice fails rather than go out on another credential. This client, holding its account token and
// the shared token, sends a marked message through the real listener (listenerservertest) to the
// role's old holder A after B took the role. With the keys unavailable the client makes the send
// again on its identity token after each Retry-After while its window lasts, never on the shared
// token, and the send then fails as unavailable, to be retried, and the stream holds no copy for A,
// for B or on the role's kept lane, the one place a later copy for B comes from. The control is the
// same send with the keys served: kept for the role, marked, and B receives it once. Each row has
// its own listener, issuer, sessions and role, so the two run in parallel.
func TestAnIdentityTokenTheListenerCouldNotCheckIsNoRefusal(t *testing.T) {
	t.Parallel()
	for _, keysServed := range []bool{true, false} {
		name := "the issuer's key set cannot be read: the send is answered 503 and makes no unmarked copy"
		if keysServed {
			name = "control: the keys are served: the send is kept for the role, marked, and the next holder receives it"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tag := fmt.Sprintf("served-%t", keysServed)
			role := "issuer-unavailable-" + tag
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
			// Moving to each Retry-After's end keeps the retry count independent of machine load.
			// Each call has no deadline on that clock, which would jump to it and end the call;
			// the send's context bounds the call instead.
			tries := clocktest.New(time.Now())
			tries.MoveAtEachArm(t)
			client := New(listener, WithAccountTokenFile(server.AccountTokenFile(t)), WithToken(listenerservertest.SharedToken),
				WithClock(tries), WithCallDeadline(clock.DeadlineAt(time.Time{}, false)))

			a := server.Register(t, "ses_issuer_a_"+tag, "A", "aside", "btw", "steer")
			server.Claim(t, a.ID, role)
			b := server.Register(t, "ses_issuer_b_"+tag, "B", "aside", "btw", "steer")
			server.Claim(t, b.ID, role)
			text := "issuer message " + tag
			result, err := client.Send(testwait.Context(t), SendInput{
				TargetSession: a.ID, Message: text, Payload: json.RawMessage(`{}`),
				IdempotencyKey: "issuer-" + tag, Role: role,
			})

			if keysServed {
				if err != nil || result.EnvelopeID == "" || result.State != "" {
					t.Fatalf("control: the send = %+v, %v; want kept for role %s", result, err, role)
				}
				frames := b.Heard(t, []string{text})[text]
				if len(frames) != 1 || frames[0].Envelope.Role != role {
					t.Fatalf("control: B received %d copies (%v); want one marked %s", len(frames), frames, role)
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
			// A copy reaches a session's stand-in only from the stream's agent subject of that
			// session, the one subject Register has its consumer follow, and a copy for the role's
			// next holder only from the role's kept lane. The listener refused each try before any
			// route ran, and the send has returned: none of the three holds a copy.
			for _, session := range []string{a.ID, b.ID} {
				if stored := server.StoredForSession(t, session, text); stored != 0 {
					t.Fatalf("the stream holds %d copies of a send the listener could not check on %s's agent subject, want none", stored, session)
				}
			}
			if stored := server.StoredForRole(t, role, text); stored != 0 {
				t.Fatalf("the stream holds %d copies of a send the listener could not check on role %s's kept lane, want none", stored, role)
			}
		})
	}
}
