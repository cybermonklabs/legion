//go:build testhooks

package issuestate_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestAWorkerNeitherClosesNorReopensLegionWorkThatAPersonOrTheControllerDoes: in a project the
// parent-status rule lists and in one it does not, both with proven sessions on, the ordinary
// workers of a Legion tree (the implementer published on its root and the holder of its child's
// task) are refused 403 STATUS_WRITE_NOT_PERMITTED with no change to any issue or event when they
// close the working child on any status route or reopen the closed child into backlog or icebox, as
// are the architects of the tree and of another tree and another project's controller. A person and
// the project's proven controller make each of those administrative writes.
func TestAWorkerNeitherClosesNorReopensLegionWorkThatAPersonOrTheControllerDoes(t *testing.T) {
	t.Parallel()
	closed := func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree, _ childStatusRoute) {
		t.Helper()
		read.RequireIssue(t, tree.Child, "done", tree.Root)
	}
	reopen := func(version, status string) managementWrite {
		return managementWrite{name: status + " of the closed child on PATCH /api/" + version, shape: apitest.TreeShape{Child: "done", Whole: true},
			send: func(t *testing.T, rig *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
				path := "/api/" + version + "/issues/" + tree.Child
				body := map[string]any{"status": status}
				answer := as.Send(t, http.MethodPatch, path, body)
				if strings.HasSuffix(t.Name(), "/a_proven_implementer_published_on_the_root,_no_architect") && answer.Code == http.StatusForbidden {
					person := rig.Credential(t, "a personal token holding person")
					changed := person.Send(t, http.MethodPatch, path, body)
					apitest.RequireTaken(t, "plant a write after a denied request", changed, http.StatusOK)
				}
				return answer
			},
			after: func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree) {
				t.Helper()
				read.RequireIssue(t, tree.Child, status, tree.Root)
			}}
	}
	for _, project := range testserver.ManagementProjects {
		writes := statusManagementWrites(apitest.WholeTree, "the working child", apitest.ManagedChild, "done", closed)
		writes = append(writes, reopen("v1", "backlog"), reopen("v2", "icebox"))
		requireManagementWrites(t, project, func(t *testing.T, rig *testserver.LegionStatusRig) []apitest.ManagementWriter {
			return treeWriters(t, rig, false)
		}, writes)
	}
}
