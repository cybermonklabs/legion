package envoy

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Only the code tells a wait for a missing answer from every other 503, since only the time of that wait stays out of a post's
// day. Only undecided tells that the answer is missing for this post alone, since only such a post lets the later ones pass.
// Each stays the outage that it was, so the post is tried again.
func TestTheClientTellsAMissingAnswerFromEveryOtherOutage(t *testing.T) {
	t.Parallel()
	const reason = "no answer says whether the receiver may have the item"
	for _, row := range []struct {
		name, body         string
		missing, undecided bool
	}{
		{"an answer that is missing for every item", `{"code":"authorization_answer_missing","error":"` + reason + `"}`, true, false},
		{"an answer that is missing for this item", `{"code":"authorization_answer_missing","undecided":true,"error":"` + reason + `"}`, true, true},
		{"the same text with no code, as an earlier release answers", `{"error":"` + reason + `"}`, false, false},
		{"a message that may be stored", `{"code":"maybe_stored","error":"` + reason + `"}`, false, false},
		{"a listener that is not up", `{"error":"service starting"}`, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(row.body))
			}))
			defer listener.Close()
			identity, _ := identityTokenFile(t)
			client := New(listener.URL, WithAccountTokenFile(identity), WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t))))
			_, sent := client.Send(t.Context(), SendInput{TargetSession: "s1", Message: "m", IdempotencyKey: "k"})
			_, published := client.PublishToRole(t.Context(), RolePublishInput{Role: "legion-planner", Post: testPublishedPost, Message: "m", IdempotencyKey: "k"})
			for route, err := range map[string]error{"a send": sent, "a role publish": published} {
				if !errors.Is(err, ErrUnavailable) || !errors.Is(err, ErrUnreachable) {
					t.Errorf("%s answered 503 %s gave %v, want an outage that is tried again", route, row.body, err)
				}
				if got := errors.Is(err, envoybus.ErrAuthorizationAnswerMissing); got != row.missing {
					t.Errorf("%s answered 503 %s gave %v, a missing answer %v; want %v", route, row.body, err, got, row.missing)
				}
				if got := errors.Is(err, envoybus.ErrItemUndecided); got != row.undecided {
					t.Errorf("%s answered 503 %s gave %v, undecided %v; want %v", route, row.body, err, got, row.undecided)
				}
			}
		})
	}
}
