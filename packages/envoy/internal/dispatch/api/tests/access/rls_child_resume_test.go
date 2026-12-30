//go:build testhooks

package access_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAHiddenOpenBlockerHoldsAResumedChild(t *testing.T) {
	told := map[bool]map[string]string{false: {}, true: {}}
	for _, private := range []bool{false, true} {
		rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject}})
		apitest.RequireTaken(t, "create PRIV", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PRIV", "name": "Private"}), http.StatusCreated)
		if private {
			apitest.MakeProjectPrivateTo(t, rig.Database, rig.Deps.Events, "PRIV", apitest.BrokerTestPerson)
		}
		architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
		for _, route := range testserver.ChildStatusRoutes {
			root := rig.Issue(t, []string{"legion"}, "", "in_progress")
			rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
			child := rig.Issue(t, nil, root, "in_progress")
			holds := apitest.CreatedIssue(t, "file the blocker", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": "PRIV", "title": "Quartz work", "force": true})).Key
			wantRead := http.StatusOK
			if private {
				wantRead = http.StatusNotFound
			}
			apitest.RequireTaken(t, "the session's view of the blocker", architect.Send(t, http.MethodGet, "/api/v1/issues/"+holds, nil), wantRead)
			apitest.SeedExec(t, rig.Database, "the blocker", `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, child, holds)
			apitest.RequireTaken(t, "the architect parks its child on "+route.Name,
				route.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
			resumed := route.Write(t, rig, architect, child, "todo", false)
			answer := strings.ReplaceAll(resumed.Body.String(), child, "CHILD")
			if resumed.Code != http.StatusForbidden || !strings.Contains(answer, "open dependency") {
				t.Errorf("private %t, %s: the team starts the held child: %d %.300s, want 403 for its open dependency", private, route.Name, resumed.Code, answer)
			}
			if private && (strings.Contains(answer, holds) || strings.Contains(answer, "Quartz")) {
				t.Errorf("LEAK %s: %.300s", route.Name, answer)
			}
			told[private][route.Name] = answer
			apitest.SeedExec(t, rig.Database, "the blocker ends", `update issues set status = 'done', closed_at = now() where key = $1`, holds)
			if freed := route.Write(t, rig, architect, child, "todo", false); freed.Code != http.StatusOK {
				t.Errorf("private %t, %s: once the blocker is done the team may not start the child: %d %.300s", private, route.Name, freed.Code, freed.Body)
			}
		}
	}
	if len(told[false]) == 0 {
		t.Fatal("VACUOUS: no route exercised child resume")
	}
	for name, open := range told[false] {
		if told[true][name] != open {
			t.Errorf("%s: %s with the blocker public, %s with it hidden", name, open, told[true][name])
		}
	}
	t.Logf("RESUME %d routes, public and hidden: %v", len(told[false]), told[false])
}
