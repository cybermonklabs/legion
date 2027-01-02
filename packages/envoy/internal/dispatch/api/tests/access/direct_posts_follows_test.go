//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// The follows of a direct conversation are read by a person and by the agents in it, and nobody follows it or leaves it. To
// any other agent its posts read as posts that nobody holds.
func TestADirectConversationsFollowsAreItsReadersAlone(t *testing.T) {
	t.Parallel()
	f := newDirectPostSight(t)
	type send func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder
	as := func(session string) send {
		return func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
			return f.as(t, session, apitest.SightOutsider, apitest.SightSeen, method, path, body)
		}
	}
	change := func(state string) map[string]any { return map[string]any{"kind": "comment", "state": state} }
	for who, caller := range map[string]struct {
		ask     send
		status  int
		refusal string
	}{
		"a person": {func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, method, path, body, apitest.SightOutsider)
		}, http.StatusConflict, "NOT_AN_ISSUE_MESSAGE"},
		"the agent of the conversation, by a credential of one project": {as(directSeenAgent), http.StatusForbidden, "PROJECT_SCOPE"},
	} {
		for _, id := range []string{f.seen.id, f.seen.answer, f.seen.id[:13]} {
			requireDirectHolds(t, who+" reads its follows", caller.ask(t, http.MethodGet, "/api/v2/follows?node="+id, nil), `"total":1`, `"agent":"`+directSeenAgent+`"`, `"how":"writer"`)
			for _, state := range []string{"following", "stopped"} {
				refused := caller.ask(t, http.MethodPut, "/api/v2/follows/"+directSeenAgent+"/"+id, change(state))
				if said, _ := testserver.RefusalOf(t, refused); refused.Code != caller.status || said != caller.refusal {
					t.Errorf("%s puts the follow %s: %d %s, want %d %s", who, state, refused.Code, refused.Body, caller.status, caller.refusal)
				}
			}
		}
	}
	other := as(directUnknownAgent)
	for _, id := range []string{f.seen.id, f.seen.answer} {
		requireDirectAnswersAlike(t, "another agent reads the follows", other(t, http.MethodGet, "/api/v2/follows?node="+id, nil),
			other(t, http.MethodGet, "/api/v2/follows?node="+uuid.NewString(), nil))
		requireDirectAnswersAlike(t, "another agent follows", other(t, http.MethodPut, "/api/v2/follows/"+directUnknownAgent+"/"+id, change("following")),
			other(t, http.MethodPut, "/api/v2/follows/"+directUnknownAgent+"/"+uuid.NewString(), change("following")))
	}
}
