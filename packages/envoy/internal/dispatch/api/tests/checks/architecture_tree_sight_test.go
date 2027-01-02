//go:build testhooks

package checks_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestTheArchitectureTreeNamesAParentAndAPrioritysSourceWhereItsReaderSeesThem reads the tree of a project with two issues
// that have their priority from their parent: one parent stands in the same project, the other in a second one. Who doesn't
// see the second project gets the priority without the parent's key.
func TestTheArchitectureTreeNamesAParentAndAPrioritysSourceWhereItsReaderSeesThem(t *testing.T) {
	t.Parallel()
	const member, outsider, limited = apitest.BrokerTestPerson, "erin@example.com", apitest.AccessRestricted
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, rig.Database, "an architecture source", `
		insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by) values ($1, 1, 'acme/widgets', 'main', 7, '{"kind":"user","id":"alice"}')`, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "its snapshot", `
		insert into architecture_snapshots (id, project_key, commit, files) values (1, $1, 'c1', '{}')`, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "its component", `
		insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values ($1, 'delivery', 'Delivery', '', null, 1, 1)`, apitest.BrokerTestProject)
	under := func(project string, priority int) (parent, child string) {
		parent = rig.Issue(t, project, "A parent in "+project, map[string]any{"priority": priority})
		return parent, rig.Issue(t, apitest.BrokerTestProject, "Work under a parent in "+project, map[string]any{
			"parent": parent, "components": map[string]any{"mode": "explicit", "ids": []string{"delivery"}},
		})
	}
	seenParent, seenWork := under(apitest.BrokerTestProject, 2)
	otherParent, otherWork := under(apitest.PrivateTestProject, 1)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", apitest.BrokerTestProject)

	type placed struct {
		Key              string
		Parent           string
		PriorityFrom     string `json:"priority_from"`
		ResolvedPriority int    `json:"resolved_priority"`
	}
	requireTree := func(when, login string, seesOther bool) {
		t.Helper()
		want := map[string]placed{
			seenWork:  {Key: seenWork, Parent: seenParent, PriorityFrom: seenParent, ResolvedPriority: 2},
			otherWork: {Key: otherWork, ResolvedPriority: 1},
		}
		if seesOther {
			want[otherWork] = placed{Key: otherWork, Parent: otherParent, PriorityFrom: otherParent, ResolvedPriority: 1}
		}
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/projects/" + apitest.BrokerTestProject + "/architecture"
			answer := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
			apitest.RequireTaken(t, when+", read "+path+" as "+login, answer, http.StatusOK)
			if named := strings.Contains(answer.Body.String(), otherParent); named != seesOther {
				t.Errorf("%s, %s as %s names %s: %t, want %t", when, path, login, otherParent, named, seesOther)
			}
			tree := apitest.DecodeBody[struct {
				Components []struct{ Issues []placed }
			}](t, answer)
			if len(tree.Components) != 1 || len(tree.Components[0].Issues) != len(want) {
				t.Fatalf("%s, %s as %s: %s, want one component with %d issues", when, path, login, answer.Body, len(want))
			}
			for _, issue := range tree.Components[0].Issues {
				if issue != want[issue.Key] {
					t.Errorf("%s, %s as %s answers %+v, want %+v", when, path, login, issue, want[issue.Key])
				}
			}
		}
	}
	requireTree("while every project is public", outsider, true)
	requireTree("while every project is public", limited, false)
	rig.MakePrivate(t)
	requireTree("while a project is private", member, true)
	requireTree("while a project is private", outsider, false)
}
