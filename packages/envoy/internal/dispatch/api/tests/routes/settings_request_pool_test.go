//go:build testhooks

package routes_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheSettingsNameTheSameSessionsInEachStateOfRowSecurity reads the settings beside a request pool: with row security off,
// with it off and a member limited, and with it on. The row of the first session places it in a project that the limited
// member does not see, and the row policies hide that row from them. A login of it named a project that they do see, so they
// may write to it, and the settings have to name it in every state. At the end the settings are hidden from the role of
// requests, and the answer stays: the route reads them as the server.
func TestTheSettingsNameTheSameSessionsInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		outsider, limited = "erin@example.com", "dave@example.com"
		otherProject      = "ELSEWHERE"
		shared, private   = "session-of-two-projects", "session-of-the-private-project"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, app.MountForTest),
	})
	rig.CreateProject(t, otherProject)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	for session, projects := range map[string][2]string{
		shared:  {otherProject, apitest.BrokerTestProject},
		private: {apitest.PrivateTestProject, apitest.PrivateTestProject},
	} {
		apitest.SeedExec(t, rig.Database, "place "+session, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, projects[1])
		apitest.SeedExec(t, rig.Database, "use "+session, `
			insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys) values ($1, $2, $3, true, array[$4::text])`,
			session, apitest.BrokerTestPerson, projects[0], projects[1])
	}
	store := func(session string) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "store "+session, `
			insert into new_issue_settings (singleton, label, session, updated_by) values (true, 'intake', $1, '{"kind":"user","id":"alice"}')
			on conflict (singleton) do update set session = excluded.session`, session)
	}
	require := func(when, login, session string) {
		t.Helper()
		parts, _ := settingsOf(t, login+" reads the settings while "+when, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, settingsPath, nil, login))
		if got, want := string(parts["new_issue"]), `{"label":"intake","session":"`+session+`"}`; got != want {
			t.Errorf("while %s, %s reads %s, want %s", when, login, got, want)
		}
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		outside := []string{outsider}
		if state.Policies {
			outside = append(outside, limited)
		}
		state.RequireRole(t, "the settings", func() {
			store(private)
			require(state.Name, apitest.BrokerTestPerson, private)
			for _, login := range outside {
				require(state.Name, login, "")
			}
			store(shared)
			for _, login := range append(outside, apitest.BrokerTestPerson) {
				require(state.Name, login, shared)
			}
		})
	})

	storetest.HideFromRequests(t, rig.Database, "new_issue_settings", `singleton`)
	require("the settings are hidden from the role of requests", limited, shared)
}
