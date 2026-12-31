//go:build testhooks

package issues_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedLaunchPad(t *testing.T, database *store.Store, project string, snapshot int) {
	t.Helper()
	apitest.SeedExec(t, database, "the architecture source of "+project, `insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by) values ($1, 1, 'example/launch', 'main', 1, '{"kind":"system","id":"test"}')`, project)
	apitest.SeedExec(t, database, "the architecture snapshot of "+project, `insert into architecture_snapshots (id, project_key, commit, files) values ($2, $1, 'c1', '{}')`, project, snapshot)
	apitest.SeedExec(t, database, "the component of "+project, `insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values ($1, 'pad', 'The launch pad', '', null, $2, 1)`, project, snapshot)
}

func TestTheArchitectureTreeNamesNoHiddenParent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	parent := rig.Issue(t, apitest.PrivateTestProject, "The hidden launch", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Below the launch", map[string]any{"parent": parent})
	seedLaunchPad(t, rig.Database, apitest.BrokerTestProject, 904)
	apitest.RequireTaken(t, "attach the child", patchComponents(t, rig.Handler, child, map[string]any{"mode": "explicit", "ids": []string{"pad"}}), http.StatusOK)
	handler := routesOnRequests(t, rig.Database, rig.Served, "GET /api/v1/projects/{key}/architecture", "GET /api/v2/projects/{key}/architecture")
	require := func(when, login string, named bool) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/projects/"+apitest.BrokerTestProject+"/architecture", nil, login)
			apitest.RequireTaken(t, when+": read the tree of "+version+" as "+login, answer, http.StatusOK)
			body := answer.Body.String()
			if !strings.Contains(body, `"`+child+`"`) {
				t.Errorf("%s: %s of %s holds no %s: %s", when, version, login, child, body)
			}
			if strings.Contains(body, parent) != named {
				t.Errorf("%s: %s of %s names the parent %s: %t, want %t: %s", when, version, login, parent, !named, named, body)
			}
		}
	}
	require("every project is public", "bob", true)
	rig.MakePrivate(t)
	require("the parent is hidden", "bob", false)
	require("the parent is hidden from others", apitest.BrokerTestPerson, true)
}
