package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// TestV2DeclaredAuthority drives every declared resource rule through the mounted route with
// real data. Each complement refusal must come from the wrapper and name its rule, not merely
// from a handler that happens to refuse the same operation later.
func TestV2DeclaredAuthority(t *testing.T) {
	t.Parallel()
	tour, service := newScopeRouteTour(t)
	scopeless := tourBearer(tour.scopelessToken)
	asSession := url.Values{"session": {tourSession}}
	type valueProbe struct {
		name, method, pattern, scope, rule string
		setup                              func(*testing.T, *routeTour) scopedProbe
	}
	askMark := func(pattern string) func(*testing.T, *routeTour) scopedProbe {
		return func(t *testing.T, tour *routeTour) scopedProbe {
			path := map[string]string{}
			var id string
			if pattern == "/artifacts/{id}/asks" {
				document := tour.document(t)
				id = tour.documentAsk(t, document)
				path["id"] = document
			} else {
				issue := tour.issue(t)
				id = tour.ask(t, issue)
				path["id"], path["key"] = id, issue.Key
			}
			query := url.Values{"include": {"thread,mark"}}
			if pattern == "/asks" {
				project, _, _ := strings.Cut(path["key"], "-")
				query["project"] = []string{project}
			}
			return scopedProbe{request: tourRequest{Path: path, Query: query}, status: http.StatusOK,
				result: probeContains(id, `"mark":`, `"snoozed_until":`)}
		}
	}
	pinned := func(projectOnly bool) func(*testing.T, *routeTour) scopedProbe {
		return func(t *testing.T, tour *routeTour) scopedProbe {
			key := tour.pinIssue(t)
			project, _, _ := strings.Cut(key, "-")
			query := url.Values{"pinned": {"true"}}
			if !projectOnly {
				query["project"] = []string{project}
			}
			return scopedProbe{request: tourRequest{Path: map[string]string{"key": project}, Query: query}, status: http.StatusOK,
				result: probeContains(key)}
		}
	}
	probes := []valueProbe{
		{"waiting-on-me", http.MethodGet, "/asks", "inbox", "waiting_on=me", func(t *testing.T, tour *routeTour) scopedProbe {
			issue := tour.issue(t)
			id := tour.ask(t, issue)
			probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/asks/"+id+"/asked-of", map[string]any{"asked_of": "alice"}, "alice"), http.StatusOK)
			return scopedProbe{request: tourRequest{Query: url.Values{"waiting_on": {"me"}, "project": {tour.projectOf(t, issue)}}},
				status: http.StatusOK, result: probeContains(id)}
		}},
		{"asks-include-mark", http.MethodGet, "/asks", "inbox", "include=mark", askMark("/asks")},
		{"ask-include-mark", http.MethodGet, "/asks/{id}", "inbox", "include=mark", askMark("/asks/{id}")},
		{"document-asks-include-mark", http.MethodGet, "/artifacts/{id}/asks", "inbox", "include=mark", askMark("/artifacts/{id}/asks")},
		{"issue-asks-include-mark", http.MethodGet, "/issues/{key}/asks", "inbox", "include=mark", askMark("/issues/{key}/asks")},
		{"asked-of", http.MethodPatch, "/asks/{id}", "asks", "the member asked_of", func(t *testing.T, tour *routeTour) scopedProbe {
			id := tour.ask(t, tour.issue(t))
			return scopedProbe{request: tourRequest{Path: map[string]string{"id": id}, Body: map[string]any{"asked_of": "bob"}},
				status: http.StatusOK, result: probeContains(id, `"asked_of":"bob"`)}
		}},
		{"artifacts-with-no-slug", http.MethodGet, "/agents/{session_id}/artifacts", "messages", "a read with no slug", func(t *testing.T, tour *routeTour) scopedProbe {
			session := "session-authority-files"
			file := tour.agentFile(t, session)
			return scopedProbe{request: tourRequest{Path: map[string]string{"session_id": session}}, status: http.StatusOK, result: probeContains(file.ID)}
		}},
		{"pinned-issues", http.MethodGet, "/issues", "inbox", "pinned=true", pinned(false)},
		{"pinned-project-issues", http.MethodGet, "/projects/{key}/issues", "inbox", "pinned=true", pinned(true)},
		{"projects-include-default-assignee", http.MethodGet, "/projects", "people", "include=default_assignee", func(t *testing.T, tour *routeTour) scopedProbe {
			key := tour.project(t)
			probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/default-assignee", map[string]any{"assignee": "bob"}, "alice"), http.StatusOK)
			var offset int
			if err := tour.database.Pool.QueryRow(t.Context(), `select count(*) from projects where key < $1`, key).Scan(&offset); err != nil {
				t.Fatal(err)
			}
			return scopedProbe{request: tourRequest{Query: url.Values{"include": {"default_assignee"}, "limit": {"1"}, "offset": {strconv.Itoa(offset)}}},
				status: http.StatusOK, result: probeContains(key, `"default_assignee":"bob"`)}
		}},
		{"project-default-assignee", http.MethodPatch, "/projects/{key}", "people", "the member default_assignee", func(t *testing.T, tour *routeTour) scopedProbe {
			return scopedProbe{request: tourRequest{Path: map[string]string{"key": tour.project(t)}, Body: map[string]any{"default_assignee": "bob"}},
				status: http.StatusOK, result: probeContains(`"default_assignee":"bob"`)}
		}},
		{"project-proven-sessions-false", http.MethodPatch, "/projects/{key}", "people", "proven_sessions false", func(t *testing.T, tour *routeTour) scopedProbe {
			key := tour.project(t)
			probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/proven-sessions", nil, "alice"), http.StatusOK)
			return scopedProbe{request: tourRequest{Path: map[string]string{"key": key}, Body: map[string]any{"proven_sessions": false}},
				status: http.StatusOK, result: probeContains(`"proven_sessions":false`)}
		}},
	}
	for _, state := range []string{"answered", "declined"} {
		probes = append(probes, valueProbe{"ask-state-" + state, http.MethodPut, "/asks/{id}/state", "asks", "state " + state,
			func(t *testing.T, tour *routeTour) scopedProbe {
				id := tour.ask(t, tour.issue(t))
				body := map[string]any{"state": state, "text": "Yes.", "expected_edited_at": nil}
				if state == "declined" {
					body = map[string]any{"state": state, "reason": "The session should decide."}
				}
				return scopedProbe{request: tourRequest{Path: map[string]string{"id": id}, Body: body}, status: http.StatusOK,
					result: func(t *testing.T, response *httptest.ResponseRecorder) {
						ask := readBlockAsk(t, tour.handler, id)
						if state == "answered" && (ask.State != "answered" || ask.Answer == nil || ask.Answer.Text == nil || *ask.Answer.Text != "Yes.") {
							t.Fatalf("answered ask = %+v", ask)
						}
						if state == "declined" && (ask.Resolution == nil || ask.Resolution.Kind != "declined") {
							t.Fatalf("declined ask = %+v", ask)
						}
						probeContains(id)(t, response)
					}}
			}})
	}
	for _, state := range []string{"approved", "denied", "dismissed"} {
		scope := "approve"
		if state == "dismissed" {
			scope = "inbox"
		}
		probes = append(probes, valueProbe{"credential-state-" + state, http.MethodPut, "/credential-requests/{id}/state", scope, "state " + state,
			func(t *testing.T, tour *routeTour) scopedProbe { return scopeCredentialDecisionFixture(t, tour, state) }})
	}
	for _, probe := range probes {
		t.Run(probe.name, func(t *testing.T) {
			route := tour.requireMounted(t, probe.method, probe.pattern)
			for _, caller := range []struct{ name, token string }{
				{"every-other-scope", personalTokenHolding(t, tour.database, otherScopeProbeWords(probe.scope)...)},
				{"shared", "agent-token"}, {"scopeless", tour.scopelessToken}, {"verified-service-account", service},
			} {
				t.Run(caller.name, func(t *testing.T) {
					fixture := probe.setup(t, tour)
					fixture.request.As = tourBearer(caller.token)
					before, broker, unsubscribes, modelCalls := scopeRefusalSnapshot(t, tour)
					assertGateRefused(t, probe.name, tour.send(t, route, fixture.request, ""), probe.scope, probe.rule)
					scopeRefusalUnchanged(t, tour, before, broker, unsubscribes, modelCalls)
				})
			}
			t.Run("one-scope", func(t *testing.T) {
				fixture := probe.setup(t, tour)
				fixture.request.As = tourBearer(personalTokenHolding(t, tour.database, probe.scope))
				lookups := tour.secrets.callsTo(http.MethodPost, "/v1/machine-logins/lookup")
				response := tour.send(t, route, fixture.request, "")
				probeStatus(t, response, fixture.status)
				fixture.result(t, response)
				if probe.pattern == "/credential-requests/{id}/state" && probe.scope == "approve" &&
					tour.secrets.callsTo(http.MethodPost, "/v1/machine-logins/lookup") < lookups+2 {
					t.Fatal("the admitted decision did not read its matching record before and after the decision")
				}
			})
		})
	}
	t.Run("credential-state-invalid", func(t *testing.T) {
		route := tour.requireMounted(t, http.MethodPut, "/credential-requests/{id}/state")
		for _, body := range []any{map[string]any{"state": "unknown"}, map[string]any{}, map[string]any{"state": 7}} {
			before, broker, unsubscribes, modelCalls := scopeRefusalSnapshot(t, tour)
			response := tour.send(t, route, tourRequest{Path: map[string]string{"id": "invalid-state-record"}, Body: body, As: scopeless}, "")
			requireRefused(t, response, http.StatusBadRequest, "STATE_INVALID")
			probeContains("approved", "denied", "dismissed")(t, response)
			scopeRefusalUnchanged(t, tour, before, broker, unsubscribes, modelCalls)
		}
	})
	t.Run("partial-authorities-keep-ungated-values", func(t *testing.T) {
		issue := tour.issue(t)
		id := tour.ask(t, issue)
		response := tour.send(t, tour.requireMounted(t, http.MethodPut, "/asks/{id}/state"), tourRequest{
			Path: map[string]string{"id": id}, Query: asSession,
			Body: map[string]any{"state": "resolved", "reason": "Settled on the issue.", "actor": map[string]any{"kind": "session", "id": tourSession}},
			As:   scopeless,
		}, "")
		probeStatus(t, response, http.StatusOK)
		probeContains(id)(t, response)
		project := tour.project(t)
		for _, body := range []map[string]any{
			{"gated_steps": []string{"spec"}, "actor": map[string]any{"kind": "session", "id": tourSession}},
			{"proven_sessions": true, "actor": map[string]any{"kind": "session", "id": tourSession}},
		} {
			response := tour.send(t, tour.requireMounted(t, http.MethodPatch, "/projects/{key}"),
				tourRequest{Path: map[string]string{"key": project}, Query: asSession, Body: body, As: scopeless}, "")
			probeStatus(t, response, http.StatusOK)
			probeContains(project)(t, response)
		}
		session := "session-authority-single-file"
		file := tour.agentFile(t, session)
		response = tour.send(t, tour.requireMounted(t, http.MethodGet, "/agents/{session_id}/artifacts"),
			tourRequest{Path: map[string]string{"session_id": session}, Query: url.Values{"slug": {file.Slug}}, As: scopeless}, "")
		probeStatus(t, response, http.StatusOK)
		probeContains(file.ID)(t, response)
	})

	t.Run("a comment's states", func(t *testing.T) {
		route := tour.requireMounted(t, http.MethodPut, "/comments/{id}/state")
		issue := tour.issue(t)
		for _, state := range []struct {
			state   string
			comment func() string
		}{
			{"resolved", func() string { return tour.comment(t, issue) }},
			{"open", func() string { return tour.resolvedComment(t, issue) }},
			{"accepted", func() string { return tour.suggestion(t, issue, true) }},
			{"rejected", func() string { return tour.suggestion(t, issue, false) }},
		} {
			id := state.comment()
			set := tour.send(t, route, tourRequest{
				Path: map[string]string{"id": id}, Query: asSession,
				Body: map[string]any{"state": state.state, "actor": map[string]any{"kind": "session", "id": tourSession}}, As: scopeless,
			}, "")
			if set.Code != http.StatusOK {
				t.Errorf("the session token setting a comment %s: %d %s, want 200", state.state, set.Code, set.Body.String())
				continue
			}
			stored := readThreadComment(t, tour.handler, id)
			if state.state == "open" {
				if stored.Resolved || stored.ResolvedBy != nil {
					t.Errorf("the comment the session token reopened = %#v, want it open with no resolver", stored)
				}
				continue
			}
			if !stored.Resolved || stored.ResolvedBy == nil || stored.ResolvedBy.Kind != "session" || stored.ResolvedBy.ID != tourSession {
				t.Errorf("the comment the session token set %s is resolved %t by %#v, want resolved by the session %s",
					state.state, stored.Resolved, stored.ResolvedBy, tourSession)
			}
		}
	})

	t.Run("an agent mark by a broker token", func(t *testing.T) {
		// Project-scoped broker tokens still hold no inbox authority. A broker token held to
		// no project may mark its proved session, but not another session, on either route.
		caller := newBrokerCaller(t)
		const scoped, unscoped = "a-broker-token-for-one-project", "a-broker-token-for-no-one-project"
		tour.brokerTokens.Says(scoped, liveNamedToken(caller.jkt))
		person := liveNamedToken(caller.jkt)
		person.ProjectScope, person.Projects = ciphertoken.ProjectScopePerson, nil
		tour.brokerTokens.Says(unscoped, person)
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
			route := tour.requireMounted(t, http.MethodPatch, write.pattern)
			mark := func(token, session string) *httptest.ResponseRecorder {
				target, body := write.target(session)
				response := httptest.NewRecorder()
				tour.handler.ServeHTTP(response, caller.presenting(t, route.Method, target, token, body))
				return response
			}
			for _, session := range []string{"session-someone-else", brokerTestSession} {
				assertScopeRefused(t, write.name+" by a broker token scoped to one project marking "+session, mark(scoped, session), "inbox")
			}
			if own := mark(unscoped, brokerTestSession); own.Code != http.StatusOK {
				t.Errorf("%s by a broker token for %s held to no one project, marking its own session: %d %s, want 200",
					write.name, brokerTestSession, own.Code, own.Body.String())
			}
			refused := mark(unscoped, "session-someone-else")
			if code, text := refusalOf(t, refused); refused.Code != http.StatusForbidden || code != "SESSION_SCOPE" ||
				strings.Contains(text, brokerTestSession) || !strings.Contains(text, "session-someone-else") || !strings.Contains(text, "/api/v1/whoami") {
				t.Errorf("%s by a broker token for %s held to no one project, marking another session: %d %s, "+
					"want 403 SESSION_SCOPE naming the addressed session and whoami, not the credential's session", write.name, brokerTestSession, refused.Code, refused.Body.String())
			}
		}
	})
}
