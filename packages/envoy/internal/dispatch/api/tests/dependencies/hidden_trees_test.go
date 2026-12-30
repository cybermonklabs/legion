//go:build testhooks

package dependencies_test

import (
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func plantingBesideHidden(hidden []string, seen ...string) dependencySeed {
	return func(t *testing.T, rig *dependencyRig, project string) dependencyRoles {
		t.Helper()
		roles, private := planting(seen...)(t, rig, project), planting(hidden...)(t, rig, project+"H")
		maps.Copy(roles.issues, private.issues)
		apitest.SeedExec(t, rig.Database, "hide "+private.project,
			`update projects set visibility = 'private', owner = 'bob' where key = $1`, private.project)
		return roles
	}
}

func addingTheBlocker(roles dependencyRoles) *http.Request {
	return patching("v2", "issue", map[string]any{"needs_add": []string{roles.key("blocker")}})(roles)
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestADependencyWriteHoldsTheTreesThatItsCallerDoesNotSee(t *testing.T) {
	rig := newDependencyRig(t)
	issue := []string{"issue"}
	behindHidden := plantingBesideHidden([]string{"far"}, "issue", "blocker", "beyond").then(func(roles dependencyRoles) {
		roles.waits("blocker root", "far")
		roles.waits("far", "beyond")
	})
	for i, kind := range []dependencyKind{
		{
			name: "an issue whose parent is hidden", request: addingTheBlocker, exclusive: issue, shared: []string{"blocker"},
			seed: plantingBesideHidden([]string{"above"}, "issue", "blocker").then(func(roles dependencyRoles) {
				roles.set("issue root", `parent_key = '`+roles.key("above")+`'`)
			}),
		},
		{
			name: "a blocker that waits on a hidden issue", request: addingTheBlocker, exclusive: issue, shared: []string{"blocker", "far"},
			seed: plantingBesideHidden([]string{"far"}, "issue", "blocker").then(func(roles dependencyRoles) { roles.waits("blocker root", "far") }),
		},
		{
			name: "a hidden issue that waits on a third tree", request: addingTheBlocker, exclusive: issue,
			shared: []string{"blocker", "far", "beyond"}, seed: behindHidden,
		},
		{
			name: "a hidden child of the blocker that waits on a third tree", request: addingTheBlocker, exclusive: issue,
			shared: []string{"blocker", "beyond"},
			seed: plantingBesideHidden([]string{"far"}, "issue", "blocker", "beyond").then(func(roles dependencyRoles) {
				roles.set("far root", `parent_key = '`+roles.key("blocker")+`'`)
				roles.waits("far", "beyond")
			}),
		},
		{
			name: "a plan behind a hidden issue that waits on a third tree", exclusive: issue,
			shared: []string{"blocker", "far", "beyond"}, seed: behindHidden,
			request: func(roles dependencyRoles) *http.Request {
				return roles.planRequest("issue", 1, apitest.GraphTask("work", issueNeed(roles, "blocker")))
			},
		},
	} {
		t.Run(kind.name, func(t *testing.T) {
			roles := kind.seed(t, rig, fmt.Sprintf("SEEN%d", i+1))
			want := kind.locks(roles)
			write := start(t, rig.Handler, kind.request(roles), appendsEvent)
			if held := dependencyLocksOf(t, rig.Database, write.arrives(t)); !maps.Equal(held, want) {
				t.Errorf("the write holds\n%v\nwant\n%v", held, want)
			}
			if answer := write.answers(t); answer.Code/100 != 2 {
				t.Errorf("the write answered %d %s", answer.Code, answer.Body)
			}
		})
	}
}

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAPlanWriteTellsTheHiddenIssueThatWaitsForItsIssue(t *testing.T) {
	rig := newDependencyRig(t)
	roles := plantingBesideHidden([]string{"waiter"}, "issue").then(func(roles dependencyRoles) { roles.waits("waiter", "issue") })(t, rig, "TELLS")
	before := eventsOf(t, rig.Database, roles.key("waiter"))
	roles.selects("issue", apitest.GraphTask("work"))
	if told := eventsOf(t, rig.Database, roles.key("waiter")) - before; told != 1 {
		t.Errorf("the plan write told the hidden issue %d times that what it waits for changed, want once", told)
	}
}
