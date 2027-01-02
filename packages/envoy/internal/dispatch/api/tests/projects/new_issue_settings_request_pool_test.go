//go:build testhooks

package projects_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestNewIssueSettingsAnswerTheSameInEachStateOfRowSecurity reads the settings for new issues while their session works in a
// private project. In each state of row security the project's member gets the session and everybody else gets the label
// alone. Whether the caller sees the session is asked in the role of requests. The stored pair is read under the owner rule
// that the route declares, which TestAllPublicDeploymentUnchanged shows alone.
func TestNewIssueSettingsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const member, outsider, limited, session = apitest.BrokerTestPerson, "erin@example.com", "dave@example.com", "ses-of-the-private-project"
	const path = "/api/v2/settings/new-issue"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	for _, person := range []string{outsider, limited} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
	}
	apitest.SeedExec(t, rig.Database, "the session's login", `insert into agent_sessions (id, person, target_project_keys) values ($1, $2, array[$3::text])`,
		session, member, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "the session's work", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.PrivateTestProject)
	apitest.RequireTaken(t, "name the session", apitest.DispatchRequest(t, rig.Handler, http.MethodPut, path,
		map[string]any{"label": "intake", "session": session}, member), http.StatusOK)
	rig.MakePrivate(t)

	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		state.RequireRole(t, path, func() {
			for person, sees := range map[string]string{member: session, outsider: "", limited: ""} {
				answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
				apitest.RequireTaken(t, person+" while "+state.Name, answer, http.StatusOK)
				if got, want := apitest.DecodeBody[core.NewIssueSettings](t, answer), (core.NewIssueSettings{Label: "intake", Session: sees}); got != want {
					t.Errorf("while %s, %s reads %+v, want %+v", state.Name, person, got, want)
				}
			}
		})
	})
}
