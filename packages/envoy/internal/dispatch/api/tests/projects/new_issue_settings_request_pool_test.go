//go:build testhooks

package projects_test

import (
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestNewIssueSettingsAnswerTheSameInEachStateOfRowSecurity reads the settings for new issues while their session works in a
// private project, and while it is somebody else's agent, of which a login named a project that each reader sees. In each state
// of row security a reader who sees the session gets it, and everybody else gets the label alone. The stored pair and the
// question who sees the session are both read under owner rules. The policy of agent_sessions hides the second agent from a
// limited member, so the answers stay the same with the whole table hidden from the role of requests.
func TestNewIssueSettingsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const member, outsider, limited = apitest.BrokerTestPerson, "erin@example.com", "dave@example.com"
	const path = "/api/v2/settings/new-issue"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	for _, person := range []string{outsider, limited} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
	}
	sessions := []struct {
		id, project string
		seenBy      []string
	}{
		{"ses-of-the-private-project", apitest.PrivateTestProject, []string{member}},
		{"ses-of-somebody-else", apitest.BrokerTestProject, []string{member, outsider, limited}},
	}
	for _, session := range sessions {
		apitest.SeedExec(t, rig.Database, "the session's login", `insert into agent_sessions (id, person, target_project_keys) values ($1, $2, array[$3::text])`,
			session.id, member, session.project)
		apitest.SeedExec(t, rig.Database, "the session's work", `insert into session_projects (session_id, project_key) values ($1, $2)`, session.id, session.project)
	}
	rig.MakePrivate(t)

	read := func(when string, watched func(send func())) {
		t.Helper()
		for _, session := range sessions {
			apitest.RequireTaken(t, "name "+session.id, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, path,
				map[string]any{"label": "intake", "session": session.id}, member), http.StatusOK)
			watched(func() {
				for _, person := range []string{member, outsider, limited} {
					want := core.NewIssueSettings{Label: "intake"}
					if slices.Contains(session.seenBy, person) {
						want.Session = session.id
					}
					answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
					apitest.RequireTaken(t, person+" while "+when, answer, http.StatusOK)
					if got := apitest.DecodeBody[core.NewIssueSettings](t, answer); got != want {
						t.Errorf("while %s, %s reads %+v, want %+v", when, person, got, want)
					}
				}
			})
		}
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		read(state.Name, func(send func()) { state.RequireRole(t, path, send) })
	})
	storetest.HideFromRequests(t, rig.Database, "agent_sessions", "true")
	read("agent_sessions is hidden from the role of requests", func(send func()) { send() })
}

// TestNewIssueSettingsHoldTheirSessionToTheGrantsOfItsOwnSnapshot takes the project of the named session from a reader after
// the router has read what they see. The route reads that again in the snapshot in which it asks for the session, so the
// reader gets the label alone, and a reader who still sees the project gets both.
func TestNewIssueSettingsHoldTheirSessionToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const path, session = "/api/v2/settings/new-issue", "ses-of-the-private-project"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	hook := &apitest.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Tracer: hook, Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	apitest.SeedSnapshotReader(t, rig.Database)
	apitest.SeedExec(t, rig.Database, "the session's login", `insert into agent_sessions (id, person, target_project_keys) values ($1, $2, array[$3::text])`,
		session, apitest.BrokerTestPerson, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "the session's work", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.PrivateTestProject)
	apitest.RequireTaken(t, "name the session", apitest.DispatchRequest(t, rig.Handler, http.MethodPut, path,
		map[string]any{"label": "intake", "session": session}, apitest.BrokerTestPerson), http.StatusOK)
	require := func(when, person, shown string) {
		t.Helper()
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
		apitest.RequireTaken(t, person+" "+when, answer, http.StatusOK)
		if got, want := apitest.DecodeBody[core.NewIssueSettings](t, answer), (core.NewIssueSettings{Label: "intake", Session: shown}); got != want {
			t.Errorf("%s %s reads %+v, want %+v", person, when, got, want)
		}
	}
	require("while the project is public", apitest.SnapshotReader, session)
	hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
	hook.Armed.Store(true)
	require("who lost the project after the router's read", apitest.SnapshotReader, "")
	if !hook.Ran.Load() {
		t.Error("the read asked nothing of what its caller sees, so nothing was taken from them")
	}
	require("who still sees the project", apitest.BrokerTestPerson, session)
}
