//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCollaboratorsAnswerTheSameInEachStateOfRowSecurity reads who worked on an issue of a public project and on one of a
// private project, at both addresses, in each state of row security. Each reader gets the same answer in all of them, and for
// an issue that they may not see the answer of a missing one. So it is without the server's own check, where the policies alone
// hide the issue.
//
// Somebody's only post on the public issue quotes a message of the private project, and the policy hides its event from whoever
// does not see that project. They are listed all the same. A limited member reads the title of an agent whose credential names no
// project, which the policy of the titles hides from them. An agent that also works in the private project holds a role of the
// public issue, and only who sees that project reads it. At the end, the tables that the route reads are hidden from the role of
// requests, one after the other. The events and the titles change nothing, since the route reads them under its owner rule, and
// the role holders and the issues each take their part of the answer with them.
func TestCollaboratorsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		member, outsider, listed, unlisted = apitest.BrokerTestPerson, "erin@example.com", "carol@example.com", "dave@example.com"
		quoting                            = "frank@example.com"
		ownDaemon                          = "the private project's own daemon"
		elsewhere                          = "ses-that-also-works-in-the-private-project"
		public, private                    = apitest.BrokerTestProject, apitest.PrivateTestProject
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	for _, person := range []string{outsider, listed, unlisted, apitest.UnlistedPerson} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
	}
	agentOf := map[string]string{public: unlisted, private: listed}
	issues := map[string]string{}
	for _, project := range []string{private, public} {
		key, agent := rig.Issue(t, project, "An issue that people work on", map[string]any{"assignee": outsider}), "ses-of-"+project
		issues[project] = key
		apitest.SeedExec(t, rig.Database, "the agent's login", `insert into agent_sessions (id, person, target_project_keys) values ($1, $2, array[$3::text])`,
			agent, agentOf[project], project)
		apitest.SeedExec(t, rig.Database, "the agent's work", `insert into session_projects (session_id, project_key) values ($1, $2)`, agent, project)
		apitest.InsertEventRow(t, rig.Database, key, "comment.created",
			fmt.Sprintf(`{"kind":"session","id":%q,"origin":{"session_title":%q}}`, agent, "The agent of "+project), `{}`, apitest.At(1))
		apitest.SeedExec(t, rig.Database, "the agent's role", `insert into issue_role_session_holders (issue_key, role, session, recorded_at) values ($1, 'tester', $2, $3)`,
			key, agent, apitest.At(2))
	}
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, rig.Database, "where the other agent works", `insert into session_projects (session_id, project_key) values ($1, $2), ($1, $3)`,
		elsewhere, public, private)
	apitest.SeedExec(t, rig.Database, "the other agent's role", `insert into issue_role_session_holders (issue_key, role, session, recorded_at) values ($1, 'reviewer', $2, $3)`,
		issues[public], elsewhere, apitest.At(2))
	quoted, post := uuid.NewString(), uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a message of the private project", `insert into messages (id, issue_key, author, body) values ($1, $2, $3::jsonb, 'The plan.')`,
		quoted, issues[private], `{"kind":"user","id":"`+member+`"}`)
	byQuoting := `{"kind":"user","id":"` + quoting + `"}`
	apitest.SeedExec(t, rig.Database, "a message that quotes it", `insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote) values ($1, $2, $3::jsonb, 'Agreed.', $4, 'The plan.')`,
		post, issues[public], byQuoting, quoted)
	apitest.InsertEventRow(t, rig.Database, issues[public], "message.created", byQuoting, fmt.Sprintf(`{"message_id":%q}`, post), apitest.At(3))
	rig.MakePrivate(t)
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, private)
	daemon.Person = apitest.UnlistedPerson
	rig.Broker.Says(ownDaemon, daemon)

	type caller struct {
		name  string
		sees  []string
		read  func(handler http.Handler, path string) *httptest.ResponseRecorder
		first map[string]string
	}
	person := func(name, login string, sees ...string) caller {
		return caller{name, sees, func(handler http.Handler, path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		}, map[string]string{}}
	}
	full := []caller{
		person("a member", member, public, private),
		person("a full member who isn't on the list", outsider, public),
		{ownDaemon + ", whose person isn't on the list", []string{public, private}, func(handler http.Handler, path string) *httptest.ResponseRecorder {
			answer := httptest.NewRecorder()
			handler.ServeHTTP(answer, rig.Caller.Presenting(t, http.MethodGet, path, ownDaemon, nil))
			return answer
		}, map[string]string{}},
	}
	limited := []caller{
		person("a limited member on the list", listed, private),
		person("a limited member who isn't on the list", unlisted, public),
	}
	patterns := []string{"/api/v1/issues/{key}/collaborators", "/api/v2/issues/{key}/collaborators"}
	ungated := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if route.Method == http.MethodGet && slices.Contains(patterns, route.Pattern) {
			ungated.Handle(route.Method+" "+route.Pattern, rig.HandlerWithNoGate(t, route))
		}
	}

	parts := func(by caller, project string) map[string]bool {
		return map[string]bool{
			`"login":"` + outsider + `"`: true, `"title":"The agent of ` + project + `"`: true, `"role":"tester"`: true,
			`"login":"` + quoting + `"`: project == public, elsewhere: project == public && slices.Contains(by.sees, private),
		}
	}
	at := func(pattern, key string) string { return strings.Replace(pattern, "{key}", key, 1) }
	requireAsFirst := func(what string, by caller, pattern, project string) {
		t.Helper()
		path := at(pattern, issues[project])
		answer := by.read(rig.Handler, path)
		body := answer.Body.String()
		if answer.Code != http.StatusOK {
			t.Fatalf("%s, %s reads %s: %d %s, want 200", what, by.name, path, answer.Code, body)
		}
		if _, asked := by.first[path]; !asked {
			by.first[path] = body
			for part, shown := range parts(by, project) {
				if strings.Contains(body, part) != shown {
					t.Errorf("%s, %s reads %s in %s: %t, want %t: %s", what, by.name, part, path, !shown, shown, body)
				}
			}
		}
		if body != by.first[path] {
			t.Errorf("%s, %s reads %s:\n%s\nwant what it answered first:\n%s", what, by.name, path, body, by.first[path])
		}
	}
	requireAsMissing := func(what string, handler http.Handler, by caller, pattern, project string) {
		t.Helper()
		key, missing := issues[project], project+"-999"
		got, want := by.read(handler, at(pattern, key)), by.read(handler, at(pattern, missing))
		if got.Code != http.StatusNotFound || got.Code != want.Code || got.Body.String() != strings.ReplaceAll(want.Body.String(), missing, key) {
			t.Errorf("%s, %s reads %s: %d %s, want what a missing issue answers, %d %s", what, by.name, at(pattern, key), got.Code, got.Body, want.Code, want.Body)
		}
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", private)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", public)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = slices.Concat(full, limited)
		}
		for _, pattern := range patterns {
			state.RequireRole(t, pattern, func() {
				for _, by := range callers {
					for _, project := range []string{public, private} {
						if slices.Contains(by.sees, project) {
							requireAsFirst("while "+state.Name, by, pattern, project)
						} else {
							requireAsMissing("while "+state.Name, rig.Handler, by, pattern, project)
						}
					}
				}
			})
			if state.Policies {
				requireAsMissing("without the server's own check, while "+state.Name, ungated, full[1], pattern, private)
			}
		}
	})

	storetest.HideFromRequests(t, rig.Database, "events", "true")
	storetest.HideFromRequests(t, rig.Database, "session_titles", "true")
	for _, pattern := range patterns {
		for _, by := range []caller{full[1], limited[1]} {
			requireAsFirst("with the events and the titles hidden from the role of requests", by, pattern, public)
		}
	}
	storetest.HideFromRequests(t, rig.Database, "issue_role_session_holders", "true")
	for _, pattern := range patterns {
		answer := full[0].read(rig.Handler, at(pattern, issues[public]))
		if body := answer.Body.String(); answer.Code != http.StatusOK || strings.Contains(body, `"role":`) {
			t.Errorf("with the role holders hidden from the role of requests, %s answers %d %s, want 200 without a role", pattern, answer.Code, body)
		}
	}
	storetest.HideFromRequests(t, rig.Database, "issues", "true")
	for _, pattern := range patterns {
		requireAsMissing("with the issues hidden from the role of requests", ungated, full[0], pattern, public)
	}
}
