//go:build testhooks

package projects_test

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func newSettingsServer(t *testing.T, register testserver.RegisterServer) *accessServer {
	t.Helper()
	const controller = "ses_controller"
	served := newAccessServer(t, register)
	apitest.SeedExec(t, served.Database, "give the private project a controller",
		`insert into project_controllers (project_key, session, written_at) values ($1, $2, now())`, accessHidden, controller)
	for _, who := range []struct{ name, session, person, project string }{
		{"the owner's agent for the settings of the private project", "ses_settings", apitest.AccessOwner, accessHidden},
		{"an agent for settings whose person is on no list", "ses_settings_full", apitest.AccessFull, accessHidden},
	} {
		answer := apitest.SignInApproveAnswer(served.signs.Jkt)
		answer.Session, answer.Scope = who.session, model.ScopePerson+" "+model.ScopeSettings
		served.addAgent(t, who.name, answer, who.person, who.project)
	}
	proven := apitest.LiveNamedToken(served.signs.Jkt)
	proven.Session = controller
	served.addAgent(t, "the private project's controller", proven, apitest.AccessFull, accessHidden)
	return served
}

// TestAProjectsSettingsAnswerTheSameOnTheRequestPool sends each write of a project's settings to a server beside a request pool
// and to one without it, where the same statements run as the tables' owner: with row security off, with it off and two members
// limited, and with it on. Each caller gets the same answers from both servers, and both store the same. Among them are an agent
// with the scope for settings and the project's controller, which needs no scope for its own project. At the end, a person
// and the public project are hidden from the role of requests, and the writes no longer find them: what a write reads and changes
// of a project, it reads and changes in that role.
func TestAProjectsSettingsAnswerTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	const repo, stranger = "sample/guide", "nobody@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	before := newSettingsServer(t, nil)
	beside := newSettingsServer(t, testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest))

	type write struct {
		method, path string
		body         any
	}
	v1 := func(project, rest string) string { return "/api/v1/projects/" + project + "/" + rest }
	writes := func(project string) []write {
		v2 := "/api/v2/projects/" + project
		return []write{
			{http.MethodPut, v1(project, "default-assignee"), map[string]any{"assignee": apitest.AccessRestricted}},
			{http.MethodPut, v1(project, "default-assignee"), map[string]any{"assignee": stranger}},
			{http.MethodPut, v1(project, "default-repository"), map[string]any{"repo": repo}},
			{http.MethodPut, v1(project, "default-repository"), map[string]any{"repo": repo}},
			{http.MethodPut, v1(project, "proven-sessions"), nil},
			{http.MethodDelete, v1(project, "proven-sessions"), nil},
			{http.MethodPatch, v2, map[string]any{"default_assignee": apitest.AccessFull, "proven_sessions": true}},
			{http.MethodPatch, v2, map[string]any{"default_assignee": stranger}},
			{http.MethodPatch, v2, map[string]any{"gated_steps": []string{"criteria", "spec"}}},
			{http.MethodPatch, v2, map[string]any{"default_repository": nil, "gated_steps": []string{}, "proven_sessions": false}},
		}
	}
	times := regexp.MustCompile(`"created_at":"[^"]*"|"event_ids":\[[0-9,]*\]`)
	answered := func(answer *httptest.ResponseRecorder) string {
		return http.StatusText(answer.Code) + " " + times.ReplaceAllString(answer.Body.String(), "")
	}
	taken := map[string]bool{}
	limit := func() { before.limit(t); beside.limit(t) }
	testserver.InEachRowSecurityState(t, beside.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for at, caller := range beside.callers {
			for _, project := range []string{accessMissing, accessOpen, accessHidden} {
				for _, write := range writes(project) {
					want, got := before.callers[at].send(write.method, write.path, write.body), caller.send(write.method, write.path, write.body)
					if answered(got) != answered(want) {
						t.Errorf("while %s, %s %s %v by %s answers %d %s, and without a request pool %d %s",
							state.Name, write.method, write.path, write.body, caller.name, got.Code, got.Body, want.Code, want.Body)
					}
					if got.Code == http.StatusOK && project == accessHidden {
						taken[caller.name] = true
					}
				}
			}
			if want, got := before.kept(t), beside.kept(t); !slices.Equal(got, want) {
				t.Errorf("while %s, the writes of %s leave %s", state.Name, caller.name, storedApart(got, want))
			}
		}
		for _, write := range writes(accessHidden) {
			state.RequireRole(t, write.method+" "+write.path, func() {
				before.callers[0].send(write.method, write.path, write.body)
				beside.callers[0].send(write.method, write.path, write.body)
			})
		}
	})
	for _, writer := range []string{"the owner", "the owner's agent for the settings of the private project", "the private project's controller", "the private project's daemon"} {
		if !taken[writer] {
			t.Errorf("no write of %s changed the private project, so nothing here is about it", writer)
		}
	}

	storetest.HideFromRequests(t, beside.Database, "people", `email = '`+apitest.AccessFull+`'`)
	for _, write := range []write{
		{http.MethodPut, v1(accessOpen, "default-assignee"), map[string]any{"assignee": apitest.AccessFull}},
		{http.MethodPatch, "/api/v2/projects/" + accessOpen, map[string]any{"default_assignee": apitest.AccessFull}},
	} {
		apitest.WantAccess(t, write.method+" "+write.path+" that names a person hidden from requests",
			beside.callers[0].send(write.method, write.path, write.body), http.StatusBadRequest, apicode.AssigneeNotAllowed)
	}
	storetest.HideFromRequests(t, beside.Database, "projects", `key = '`+accessOpen+`'`)
	for _, write := range writes(accessOpen) {
		if answer := beside.callers[0].send(write.method, write.path, write.body); answer.Code != http.StatusNotFound && answer.Code != http.StatusBadRequest {
			t.Errorf("with the project hidden from requests, %s %s %v answers %d %s, want that it isn't found", write.method, write.path, write.body, answer.Code, answer.Body)
		}
	}
}

// TestTheNewIssueSettingsAnswerTheSameOnTheRequestPool reads what the search bar files a new issue with, beside a request pool and
// without one, in each state of row security. The setting names an agent, and a reader gets the name only where they may see
// the agent: one of the public project, one of the private project, and one that has worked in both. At the end, the agent's
// logins are hidden from the role of requests, and a limited member no longer gets its name: the route asks in that role
// whether the reader sees the agent.
func TestTheNewIssueSettingsAnswerTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	const path, inOpen, inHidden, inBoth = "/api/v2/settings/new-issue", "ses_in_open", "ses_in_hidden", "ses_in_both"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	before := newSettingsServer(t, nil)
	beside := newSettingsServer(t, testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest))
	for _, served := range []*accessServer{before, beside} {
		for session, projects := range map[string][]string{inOpen: {accessOpen}, inHidden: {accessHidden}, inBoth: {accessOpen, accessHidden}} {
			apitest.SeedExec(t, served.Database, "place the agent "+session,
				`insert into session_projects (session_id, project_key) select $1, unnest($2::text[])`, session, projects)
			apitest.SeedExec(t, served.Database, "give the agent "+session+" a login",
				`insert into agent_sessions (id, person, target_project_keys) values ($1, $2, $3)`, session, apitest.AccessOwner, projects)
		}
	}
	name := func(session string) {
		for _, served := range []*accessServer{before, beside} {
			saved := served.Send(t, http.MethodPut, path, map[string]any{"label": "intake", "session": session}, apitest.AccessOwner)
			apitest.WantAccess(t, "name "+session+" in the setting", saved, http.StatusOK, apicode.Code{})
		}
	}
	const member, limitedElsewhere = 2, 4
	limit := func() { before.limit(t); beside.limit(t) }
	testserver.InEachRowSecurityState(t, beside.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, session := range []string{inOpen, inHidden, inBoth} {
			name(session)
			for at, caller := range beside.callers {
				want, got := before.callers[at].send(http.MethodGet, path, nil), caller.send(http.MethodGet, path, nil)
				if got.Code != want.Code || got.Body.String() != want.Body.String() {
					t.Errorf("while %s and the setting names %s, %s gets %d %s, and without a request pool %d %s",
						state.Name, session, caller.name, got.Code, got.Body, want.Code, want.Body)
				}
			}
			shown := ""
			if session == inOpen {
				shown = session
			}
			for _, at := range []int{member, limitedElsewhere} {
				got := beside.callers[at].send(http.MethodGet, path, nil)
				if set := apitest.DecodeBody[core.NewIssueSettings](t, got); set != (core.NewIssueSettings{Label: "intake", Session: shown}) {
					t.Errorf("while %s and the setting names %s, %s gets %+v, want the label and %q", state.Name, session, beside.callers[at].name, set, shown)
				}
			}
		}
		state.RequireRole(t, "GET "+path, func() { beside.callers[member].send(http.MethodGet, path, nil) })
	})

	name(inOpen)
	storetest.HideFromRequests(t, beside.Database, "agent_sessions", `id = '`+inOpen+`'`)
	got := apitest.DecodeBody[core.NewIssueSettings](t, beside.callers[limitedElsewhere].send(http.MethodGet, path, nil))
	if want := (core.NewIssueSettings{Label: "intake"}); got != want {
		t.Errorf("with the agent's logins hidden from requests, a limited member gets %+v, want %+v", got, want)
	}
}
