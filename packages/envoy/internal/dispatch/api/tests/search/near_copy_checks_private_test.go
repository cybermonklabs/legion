//go:build testhooks

package search_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestNearCopyCheckReadsConcealAPrivateAgent: an agent of another project made the issue of a near-copy check. Once that
// project is private, a person outside it reads the check without the agent's name, in the list of v1 and by the check's
// id. A member reads the name, and while nothing is private so does the other person.
func TestNearCopyCheckReadsConcealAPrivateAgent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.BrokerTestProject, "An issue that an agent made", nil)
	const agent = "agent-of-the-private-project"
	apitest.SeedExec(t, rig.Database, "an agent of the private project", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice')`, agent, apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "the agent's check", `update near_copy_checks set actor_kind = 'session', actor_id = $1 where issue_key = $2`, agent, issue)

	require := func(reader, login, kind, id string) {
		t.Helper()
		get := func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
		listed := get("/api/v1/near-copy-checks?project=" + apitest.BrokerTestProject)
		apitest.RequireTaken(t, reader+" lists the checks", listed, http.StatusOK)
		checks := apitest.DecodeBody[model.NearCopyChecksPage](t, listed).Checks
		at := slices.IndexFunc(checks, func(check model.NearCopyCheck) bool { return check.Issue != nil && *check.Issue == issue })
		if at < 0 {
			t.Fatalf("%s reads no check of %s: %s", reader, issue, listed.Body)
		}
		read := map[string]model.NearCopyCheck{"the list": checks[at]}
		for _, version := range []string{"v1", "v2"} {
			one := get("/api/" + version + "/near-copy-checks/" + checks[at].ID)
			apitest.RequireTaken(t, reader+" reads the check at "+version, one, http.StatusOK)
			read[version] = apitest.DecodeBody[model.NearCopyCheck](t, one)
		}
		for where, check := range read {
			if check.ActorKind != kind || check.ActorID != id {
				t.Errorf("%s reads %s %s in %s, want %s %s", reader, check.ActorKind, check.ActorID, where, kind, id)
			}
		}
	}
	require("a person outside the project while nothing is private", "bob", "session", agent)
	rig.MakePrivate(t)
	require("a person outside the private project", "bob", "system", contracts.DispatchHiddenWorkflowActorID)
	require("a member of the private project", apitest.BrokerTestPerson, "session", agent)
}
