//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
			writers := treeWriters(t, rig, false)
			for i := range writers {
				if writers[i].Name == "a proven implementer published on the root, no architect" {
					writers[i].As = rig.ProvenSession(t, apitest.ChildStatusController)
				}
			}
			return writers
		}, writes, seedWorkerCloseReopenTree)
	}
}

func seedWorkerCloseReopenTree(rig *testserver.LegionStatusRig, t *testing.T, shape apitest.TreeShape) apitest.ManagedTree {
	t.Helper()
	root := seedWorkerCloseReopenIssue(t, rig, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect),
		issues.IssueRoleHolderForTest{Role: "implementer", Session: apitest.ImplementerOfTheRoot})
	childStatus := shape.Child
	if childStatus == "done" {
		childStatus = model.IssueStatusTriage
	}
	child := seedWorkerCloseReopenIssue(t, rig, nil, root, childStatus)
	if shape.Child == "done" {
		testserver.SetChildStatusAsPerson(t, rig, child, "done")
	}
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
	var key string
	ctx := t.Context()
	project := apitest.BrokerTestProject
	err := pgx.BeginFunc(ctx, rig.Database.Pool, func(tx pgx.Tx) error {
		rank, err := boardrank.NewIssueRank(ctx, tx, project, parent)
		if err != nil {
			return err
		}
		var madeAt time.Time
		var creation int64
		var ownEvents, parentEvents, versions int
		err = tx.QueryRow(ctx, seedWorkerIssueSQL, project, rig.Title(), labels, parent, status, apitest.SeededWriter, rank).
			Scan(&key, &madeAt, &creation, &ownEvents, &parentEvents, &versions)
		if err != nil {
			return err
		}
		wantOwnEvents, wantParentEvents := 1, 0
		if status != model.IssueStatusTriage {
			wantOwnEvents++
			if parent != "" {
				wantParentEvents++
			}
		}
		if ownEvents != wantOwnEvents || parentEvents != wantParentEvents || versions != 1 {
			return fmt.Errorf("%s: seeded %d issue events, %d parent events and %d spec versions, want %d, %d and 1",
				key, ownEvents, parentEvents, versions, wantOwnEvents, wantParentEvents)
		}
		actor := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
		nodes := []graphstore.Node{
			graphstore.Created(graphstore.IssueNode(key, project, actor, madeAt)),
			graphstore.Created(graphstore.ArtifactNode(key+"/spec", project, "", actor, madeAt)),
		}
		for i := range nodes {
			nodes[i].SourceEvent = creation
		}
		return graphstore.Write(ctx, tx, nodes, nil)
	})
	if err != nil {
		t.Fatalf("seed a Legion issue in %s under %q: %v", status, parent, err)
	}
	return key
}

const seedWorkerIssueSQL = `
		with reserved as (
			update projects set next_number = next_number + 1 where key = $1
			returning key, next_number - 1 as number, default_assignee
		), seeded as (
			insert into issues (key, project_key, number, title, labels, parent_key, status, rank,
				created_by, assignee, last_seq, last_event_at, last_event_at_seq)
			select key || '-' || number, key, number, $2, coalesce($3::text[], '{}'), nullif($4, ''),
				$5::text, $7, $6::jsonb, default_assignee, seq, now(), seq
			from reserved cross join (select case when $5 = 'triage' then 1 else 2 end as seq) as history_len
			returning *
		), spec as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
			select key, project_key, 'spec', 'spec.md', 'doc', true, created_by, created_at
			from seeded
			returning id, issue_key
		), spec_version as (
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select spec.id, 1, '', jsonb_build_array(seeded.created_by), seeded.created_at
			from spec join seeded on seeded.key = spec.issue_key
			returning id
		), history as (
			select key, created_at, status, jsonb_build_object(
				'key', key, 'project', project_key, 'number', number, 'title', title,
				'labels', labels, 'parent', parent_key, 'rank', rank, 'assignee', assignee,
				'created_at', created_at, 'created_by', created_by, 'updated_at', updated_at,
				'primary_artifact_id', spec.id
			) as issue
			from seeded join spec on spec.issue_key = seeded.key
		), own_events as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
			select key, 1, 'issue.created', $6::jsonb,
				issue || jsonb_build_object('status', 'triage', 'last_seq', 1), false, created_at, created_at
			from history
			union all
			select key, 2, 'issue.updated', $6::jsonb,
				issue || jsonb_build_object('status', status, 'last_seq', 2, 'changed', array['status']),
				false, created_at, created_at
			from history where status <> 'triage'
			returning id, seq
		), parent_sequence as (
			update issues p set last_seq = p.last_seq + 1, last_event_at = now(),
				last_event_at_seq = p.last_seq + 1, updated_at = greatest(p.updated_at, now())
			from seeded where p.key = seeded.parent_key and seeded.status <> 'triage'
			returning p.key, p.last_seq, seeded.key as child
		), parent_event as (
			insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
			select key, last_seq, 'child.status', $6::jsonb,
				jsonb_build_object('child_key', child, 'from', 'triage', 'to', $5::text), false, now(), now()
			from parent_sequence
			returning seq
		)
		select key, created_at, (select id from own_events where seq = 1),
			(select count(*) from own_events), (select count(*) from parent_event), (select count(*) from spec_version)
		from seeded
`
