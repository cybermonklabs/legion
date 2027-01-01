//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// TestV2DeclaredAuthority is c-authority of dispatch://INFRA-4071: the authority the states, fields
// and query values of the /api/v2 routes need holds at run time, declared on the routes' rows and
// held by their wrapper (gateV2Authorities) before the handler runs. A session token that holds no
// person scope - alice's personal token holding no scope, acting for tourSession - resolves,
// reopens, accepts and rejects a comment as that session, which no state of a comment declares
// an authority for, resolves an ask, and changes a project's gated steps, but is refused 403
// OAUTH_SCOPE_REQUIRED naming person for an ask's answer, an ask's asked_of, waiting_on=me,
// pinned=true, a claim's force and a project's default assignee; a person's token without approve
// is refused an approval naming approve; a broker token scoped to one project is refused an agent
// mark naming person, whichever session it marks, and one held to no project, which holds person,
// marks its own session's agent conversation and is refused 403 SESSION_SCOPE for another
// session's, on PATCH /api/v2/me/marks/{kind}/{id} and in an agent item of PATCH
// /api/v2/me/marks alike. A case whose route /api/v2 does not serve fails (requireMounted).
//
// Each refusal of a declared value must be the wrapper's own, whose text names the rule
// (assertGateRefused): the ask's answer is refused by its handler too, so a code alone would pass
// a wrapper that skipped it. Its negative control: a scratch build whose gateV2Authorities skips
// the state rules answers it with the handler's own refusal, which names no rule, and this test
// fails on it.
// If this test fails because it is brittle, delete it.
func TestV2DeclaredAuthority(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	scopeless := testserver.TourBearer(tour.ScopelessToken)
	asSession := url.Values{"session": {apitest.TourSession}}

	t.Run("a comment's states", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPut, "/comments/{id}/state")
		issue := tour.Issue(t)
		for _, state := range []struct {
			state   string
			comment func() string
		}{
			{"resolved", func() string { return tour.Comment(t, issue) }},
			{"open", func() string { return tour.ResolvedComment(t, issue) }},
			{"accepted", func() string { return tour.Suggestion(t, issue, true) }},
			{"rejected", func() string { return tour.Suggestion(t, issue, false) }},
		} {
			id := state.comment()
			set := tour.Send(t, route, testserver.TourRequest{
				Path: map[string]string{"id": id}, Query: asSession,
				Body: map[string]any{"state": state.state, "actor": map[string]any{"kind": "session", "id": apitest.TourSession}}, As: scopeless,
			}, "")
			if set.Code != http.StatusOK {
				t.Errorf("the session token setting a comment %s: %d %s, want 200", state.state, set.Code, set.Body.String())
				continue
			}
			stored := testserver.ReadThreadComment(t, tour.Handler, id)
			if state.state == "open" {
				if stored.Resolved || stored.ResolvedBy != nil {
					t.Errorf("the comment the session token reopened = %#v, want it open with no resolver", stored)
				}
				continue
			}
			if !stored.Resolved || stored.ResolvedBy == nil || stored.ResolvedBy.Kind != "session" || stored.ResolvedBy.ID != apitest.TourSession {
				t.Errorf("the comment the session token set %s is resolved %t by %#v, want resolved by the session %s",
					state.state, stored.Resolved, stored.ResolvedBy, apitest.TourSession)
			}
		}
	})

	t.Run("an ask's states", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPut, "/asks/{id}/state")
		issue := tour.Issue(t)
		resolved := tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"id": tour.Ask(t, issue)}, Query: asSession,
			Body: map[string]any{
				"state": "resolved", "reason": "Settled on the issue.",
				"actor": map[string]any{"kind": "session", "id": apitest.TourSession},
			}, As: scopeless,
		}, "")
		if resolved.Code != http.StatusOK {
			t.Errorf("the session token resolving an ask: %d %s, want 200", resolved.Code, resolved.Body.String())
		}
		testserver.AssertGateRefused(t, "the session token answering an ask", tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"id": tour.Ask(t, issue)}, Query: asSession,
			Body: map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil}, As: scopeless,
		}, ""), model.ScopePerson, "state answered")
	})

	t.Run("an ask's asked_of", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPatch, "/asks/{id}")
		testserver.AssertGateRefused(t, "the session token handing an ask to bob", tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"id": tour.Ask(t, tour.Issue(t))}, Query: asSession,
			Body: map[string]any{"asked_of": "bob"}, As: scopeless,
		}, ""), model.ScopePerson, "the member asked_of")
	})

	t.Run("the asks waiting on me", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodGet, "/asks")
		testserver.AssertGateRefused(t, "the session token reading waiting_on=me", tour.Send(t, route, testserver.TourRequest{
			Query: url.Values{"waiting_on": {"me"}, "session": {apitest.TourSession}}, As: scopeless,
		}, ""), model.ScopePerson, "waiting_on=me")
	})

	t.Run("the issues pinned by me", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodGet, "/issues")
		testserver.AssertGateRefused(t, "the session token reading pinned=true", tour.Send(t, route, testserver.TourRequest{
			Query: url.Values{"pinned": {"true"}, "session": {apitest.TourSession}}, As: scopeless,
		}, ""), model.ScopePerson, "pinned=true")
	})

	t.Run("a claim taken by force", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPut, "/issues/{key}/claim")
		testserver.AssertScopeRefused(t, "the session token forcing a claim", tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"key": tour.Issue(t).Key}, Query: asSession,
			Body: map[string]any{"force": true, "actor": map[string]any{"kind": "session", "id": apitest.TourSession}}, As: scopeless,
		}, ""), model.ScopePerson)
	})

	t.Run("a project's fields", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPatch, "/projects/{key}")
		project := tour.Project(t)
		gated := tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"key": project}, Query: asSession,
			Body: map[string]any{"gated_steps": []string{"spec"}, "actor": map[string]any{"kind": "session", "id": apitest.TourSession}}, As: scopeless,
		}, "")
		if gated.Code != http.StatusOK {
			t.Errorf("the session token publishing gated steps: %d %s, want 200", gated.Code, gated.Body.String())
		}
		testserver.AssertGateRefused(t, "the session token setting the default assignee", tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"key": project}, Query: asSession,
			Body: map[string]any{"default_assignee": "bob"}, As: scopeless,
		}, ""), model.ScopeSettings, "the member default_assignee")
	})

	t.Run("an approval without approve, and a dismissal with person alone", func(t *testing.T) {
		route := tour.RequireMounted(t, http.MethodPut, "/credential-requests/{id}/state")
		record := uuid.NewString()
		for what, body := range map[string]map[string]any{
			"approving":             {"state": "approved", "code": "ABCD-1234"},
			"approving with scopes": {"state": "approved", "code": "ABCD-1234", "scopes": []string{model.ScopePerson}},
		} {
			testserver.AssertGateRefused(t, "a person's token without approve "+what, tour.Send(t, route, testserver.TourRequest{
				Path: map[string]string{"id": record}, Body: body, As: testserver.TourBearer(tour.PersonToken),
			}, ""), model.ScopeApprove, "state approved")
		}
		if relayed := tour.Secrets.CallsTo(http.MethodPost, "/v1/credential-requests/"+record+"/approve"); relayed != 0 {
			t.Errorf("the refused approval reached the broker %d times, want never", relayed)
		}
		tour.Secrets.Answer(http.MethodPost, "/v1/credential-requests/"+record+"/dismiss", http.StatusOK, map[string]any{
			"record_id": record, "dismissed_by": "alice", "dismissed_at": "2026-11-19T00:00:00Z",
		})
		dismissed := tour.Send(t, route, testserver.TourRequest{
			Path: map[string]string{"id": record}, Body: map[string]any{"state": "dismissed"},
			As: testserver.TourBearer(tour.PersonToken),
		}, "")
		if dismissed.Code != http.StatusOK {
			t.Errorf("a person's token without approve dismissing: %d %s, want 200", dismissed.Code, dismissed.Body.String())
		}
		if relayed := tour.Secrets.CallsTo(http.MethodPost, "/v1/credential-requests/"+record+"/dismiss"); relayed != 1 {
			t.Errorf("the dismissal reached the broker %d times, want once", relayed)
		}
	})

	t.Run("an agent mark by a broker token", func(t *testing.T) {
		caller := testserver.NewBrokerCaller(t)
		const scoped, unscoped = "a-broker-token-for-one-project", "a-broker-token-for-no-one-project"
		tour.BrokerTokens.Says(scoped, apitest.LiveNamedToken(caller.Jkt))
		person := apitest.LiveNamedToken(caller.Jkt)
		person.ProjectScope, person.Projects = ciphertoken.ProjectScopePerson, nil
		tour.BrokerTokens.Says(unscoped, person)
		for _, write := range []struct {
			name    string
			pattern string
			target  func(session string) (string, any)
		}{
			{"PATCH /api/v2/me/marks/agent/{id}", "/me/marks/{kind}/{id}", func(session string) (string, any) {
				return "/api/v2/me/marks/agent/" + session, map[string]any{"pinned": true}
			}},
			{"an agent item of PATCH /api/v2/me/marks", "/me/marks", func(session string) (string, any) {
				return "/api/v2/me/marks", map[string]any{"items": []map[string]any{{"kind": "agent", "id": session, "pinned": true}}}
			}},
		} {
			route := tour.RequireMounted(t, http.MethodPatch, write.pattern)
			mark := func(token, session string) *httptest.ResponseRecorder {
				target, body := write.target(session)
				response := httptest.NewRecorder()
				tour.Handler.ServeHTTP(response, caller.Presenting(t, route.Method, target, token, body))
				return response
			}
			for _, session := range []string{"session-someone-else", apitest.BrokerTestSession} {
				testserver.AssertScopeRefused(t, write.name+" by a broker token scoped to one project marking "+session, mark(scoped, session), model.ScopePerson)
			}
			if own := mark(unscoped, apitest.BrokerTestSession); own.Code != http.StatusOK {
				t.Errorf("%s by a broker token for %s held to no one project, marking its own session: %d %s, want 200",
					write.name, apitest.BrokerTestSession, own.Code, own.Body.String())
			}
			refused := mark(unscoped, "session-someone-else")
			if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != "SESSION_SCOPE" ||
				strings.Contains(text, apitest.BrokerTestSession) || !strings.Contains(text, "session-someone-else") || !strings.Contains(text, "/api/v1/whoami") {
				t.Errorf("%s by a broker token for %s held to no one project, marking another session: %d %s, "+
					"want 403 SESSION_SCOPE naming the addressed session and whoami, not the credential's session", write.name, apitest.BrokerTestSession, refused.Code, refused.Body.String())
			}
		}
	})
}

func TestIssueListUnreadNeedsPersonScope(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, http.MethodGet, "/issues")
	testserver.AssertGateRefused(t, "the session token reading unread=true", tour.Send(t, route, testserver.TourRequest{
		Query: url.Values{"unread": {"true"}, "session": {apitest.TourSession}},
		As:    testserver.TourBearer(tour.ScopelessToken),
	}, ""), model.ScopePerson, "unread=true")
}
