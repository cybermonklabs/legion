//go:build testhooks

package issues_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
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
			send: func(t *testing.T, _ *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
				return as.Send(t, http.MethodPatch, "/api/"+version+"/issues/"+tree.Child, map[string]any{"status": status})
			},
			after: func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree) {
				t.Helper()
				read.RequireIssue(t, tree.Child, status, tree.Root)
			}}
	}
	for _, project := range testserver.ManagementProjects {
		writes := statusManagementWrites(apitest.WholeTree, "the working child", apitest.ManagedChild, "done", closed)
		writes = append(writes, reopen("v1", "backlog"), reopen("v2", "icebox"))
		requireManagementWritesWithTree(t, project, func(t *testing.T, rig *testserver.LegionStatusRig) []apitest.ManagementWriter {
			return treeWriters(t, rig, false)
		}, writes, seedWorkerCloseReopenTree)
	}
}

func seedWorkerCloseReopenTree(rig *testserver.LegionStatusRig, t *testing.T, shape apitest.TreeShape) apitest.ManagedTree {
	t.Helper()
	root := seedWorkerCloseReopenIssue(t, rig, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect),
		issues.IssueRoleHolderForTest{Role: "implementer", Session: apitest.ImplementerOfTheRoot})
	child := seedWorkerCloseReopenIssue(t, rig, nil, root, shape.Child)
	apitest.RequireTaken(t, "the daemon publishes the child's task holder", rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPut,
		"/api/v2/issues/"+child+"/role-holder-session-set", map[string]any{"holders": []core.IssueRoleHolderSetEntryForTest{
			{Role: "implementer", Session: apitest.TaskHolderOfTheChild, Claim: testserver.ClaimTokenOf(child, "implementer"), WorksStep: true},
		}}), http.StatusOK)
	sibling := seedWorkerCloseReopenIssue(t, rig, nil, root, "todo")
	other := seedWorkerCloseReopenIssue(t, rig, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, other, testserver.ArchitectOf(apitest.ArchitectOfAnotherTree))
	return apitest.ManagedTree{Root: root, Child: child, Sibling: sibling, Other: other}
}

func seedWorkerCloseReopenIssue(t *testing.T, rig *testserver.LegionStatusRig, labels []string, parent, status string) string {
	t.Helper()
	// Each leaf needs its own issue and history. Seed those rows directly, since
	// the matrix exercises status authority and reads the whole row and event count.
	var key string
	var ownEvents, parentEvents int
	err := rig.Database.Pool.QueryRow(t.Context(), `
		with reserved as (
			update projects set next_number = next_number + 1 where key = $1
			returning key, next_number - 1 as number, default_assignee
		), seeded as (
			insert into issues (key, project_key, number, title, labels, parent_key, status, rank,
				created_by, assignee, closed_at, last_seq, last_event_at, last_event_at_seq)
			select key || '-' || number, key, number, $2, coalesce($3::text[], '{}'), nullif($4, ''),
				$5::text, lpad(number::text, 8, '0'), $6::jsonb, default_assignee,
				case when $5 = 'done' then now() end, 2, now(), 2
			from reserved
			returning *
		), history as (
			select key, created_at, closed_at, status, jsonb_build_object(
				'key', key, 'project', project_key, 'number', number, 'title', title,
				'labels', labels, 'parent', parent_key, 'rank', rank, 'assignee', assignee,
				'created_at', created_at, 'created_by', created_by, 'updated_at', updated_at
			) as issue
			from seeded
		), own_events as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
			select key, 1, 'issue.created', $6::jsonb,
				issue || jsonb_build_object('status', 'triage', 'last_seq', 1), false, created_at, created_at
			from history
			union all
			select key, 2, case when status = 'done' then 'issue.closed' else 'issue.updated' end, $6::jsonb,
				issue || jsonb_build_object('status', status, 'last_seq', 2, 'closed_at', closed_at,
					'changed', case when closed_at is null then array['status'] else array['status', 'closed_at'] end),
				false, created_at, created_at
			from history
			returning seq
		), parent_sequence as (
			update issues p set last_seq = p.last_seq + 1, last_event_at = now(),
				last_event_at_seq = p.last_seq + 1, updated_at = greatest(p.updated_at, now())
			from seeded where p.key = seeded.parent_key
			returning p.key, p.last_seq, seeded.key as child
		), parent_event as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
			select key, last_seq, 'child.status', $6::jsonb,
				jsonb_build_object('child_key', child, 'from', 'triage', 'to', $5::text), false, now(), now()
			from parent_sequence
			returning seq
		)
		select key, (select count(*) from own_events), (select count(*) from parent_event) from seeded
	`, apitest.BrokerTestProject, rig.Title(), labels, parent, status, apitest.SeededWriter).Scan(&key, &ownEvents, &parentEvents)
	if err != nil {
		t.Fatalf("seed a Legion issue in %s under %q: %v", status, parent, err)
	}
	wantParentEvents := 0
	if parent != "" {
		wantParentEvents = 1
	}
	if ownEvents != 2 || parentEvents != wantParentEvents {
		t.Fatalf("seed %s history: issue events %d, parent events %d; want 2 and %d", key, ownEvents, parentEvents, wantParentEvents)
	}
	return key
}
