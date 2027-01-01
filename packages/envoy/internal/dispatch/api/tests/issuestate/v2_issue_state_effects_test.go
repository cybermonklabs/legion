//go:build testhooks

package issuestate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestIssueStateParkStopsTheDescendantsItLeavesBeneathTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		unlink   bool
		stopped  int
		reasoned bool
	}{
		{name: "a park", stopped: 1},
		{name: "a park with its reason", stopped: 1, reasoned: true},
		{name: "a park that unlinks its children", unlink: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewLegionStatusRig(t)
			testserver.SeedProject(t, rig.BrokerTokenRig, apitest.LegionOtherProject, "Other")
			root := rig.IssueIn(t, apitest.BrokerTestProject, "", "in_progress", "legion")
			child := rig.IssueIn(t, apitest.LegionOtherProject, root, "in_progress", "legion")
			grandchild := rig.IssueIn(t, apitest.BrokerTestProject, child, "icebox", "legion")
			done := rig.IssueIn(t, apitest.BrokerTestProject, child, "done", "legion")
			body := map[string]any{"state": "backlog"}
			if tc.unlink {
				body["unlink_children"] = true
			}
			if tc.reasoned {
				body["reason"] = "Parked until the vendor answers."
			}
			apitest.RequireTaken(t, "park the root", rig.AsPerson(t, http.MethodPut, apitest.IssueStatePath(root), body), http.StatusOK)

			notices := stopNotices(t, rig)
			checkBacklogNotices(t, root, notices, stopNoticeCase{
				name: "descendants", want: map[string]int{child: tc.stopped, grandchild: tc.stopped, done: 0},
			})
			var parked int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select seq from events where issue_key = $1 and type = 'issue.updated' and payload->'changed' ? 'status'
				order by seq desc limit 1`, root).Scan(&parked); err != nil {
				t.Fatal(err)
			}
			for _, notice := range notices {
				if notice.bySeq != parked {
					t.Errorf("the notice on %s names sequence %d of the root, want its park's %d", notice.issue, notice.bySeq, parked)
				}
			}
		})
	}
}

func TestIssueStateTellsTheIssuesThatABlockerHolds(t *testing.T) {
	t.Parallel()
	const waitingProject = "WAITS"
	rig := testserver.NewRuleRig(t, true)
	apitest.CreateTestProject(t, rig.Handler, waitingProject)
	parent := rig.File(t, "Parent", "in_progress", "")
	blocker := rig.File(t, "Blocker", "in_progress", parent)
	waiting := rig.FileIn(t, waitingProject, "Waits for the blocker", "todo", "")
	above := rig.FileIn(t, waitingProject, "Waits for the parent", "todo", "")
	second := rig.File(t, "Second blocker", "in_progress", parent)
	for key, on := range map[string][]string{waiting: {blocker, second}, above: {parent}} {
		apitest.RequireTaken(t, "link "+key, apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"blocked_by": on}, "alice"), http.StatusOK)
	}
	notices := func(key string) int64 {
		return apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = $2`, key, model.IssueEligibilityChangedEventType)
	}
	put := func(what, key string, body map[string]any) {
		t.Helper()
		apitest.RequireTaken(t, what, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(key), body, "alice"), http.StatusOK)
	}
	require := func(what string, before map[string]int64, more int64) map[string]int64 {
		t.Helper()
		now := make(map[string]int64, len(before))
		for _, key := range []string{waiting, above} {
			now[key] = notices(key)
			if now[key] != before[key]+more {
				t.Errorf("%s wrote %d eligibility notices on %s, want %d", what, now[key]-before[key], key, more)
			}
		}
		return now
	}
	stand := map[string]int64{waiting: notices(waiting), above: notices(above)}
	put("move the blocker", blocker, map[string]any{"state": "testing"})
	stand = require("a move between open statuses", stand, 0)
	put("close the tree", parent, map[string]any{"state": "done", "include_children": true})
	stand = require("the close of the tree", stand, 1)
	put("reopen the blocker", blocker, map[string]any{"state": "todo"})
	require("the reopen of the blocker and of its parent", stand, 1)
	apitest.RequireTaken(t, "close the blocker", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+blocker,
		map[string]any{"status": "done"}, "alice"), http.StatusOK)

	var causes string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select coalesce(string_agg(distinct coalesce(caused_by::text, 'nobody'), ' '), 'no notice') from events where type = $1
	`, model.IssueEligibilityChangedEventType).Scan(&causes); err != nil {
		t.Fatalf("read who caused the eligibility notices: %v", err)
	}
	if causes != "{alice}" {
		t.Errorf("the eligibility notices name %s as their cause, want alice", causes)
	}
}

func TestAPatchedCloseLocksTheIssuesThatWaitForItBeforeTheProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	parent := rig.File(t, "Parent", "in_progress", "")
	blocker := rig.File(t, "Blocker", "in_progress", parent)
	waits := func(on string) string {
		waiting := rig.File(t, "Waits for "+on, "todo", "")
		apitest.RequireTaken(t, "link "+waiting, apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+waiting,
			map[string]any{"blocked_by": []string{on}}, "alice"), http.StatusOK)
		return waiting
	}
	for _, move := range []struct{ name, issue, waiting, status string }{
		{"a close", blocker, waits(blocker), "done"},
		{"a reopen that reopens its parent", blocker, waits(parent), "todo"},
	} {
		if move.status == "todo" {
			apitest.RequireTaken(t, "close the parent", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+parent,
				map[string]any{"status": "done"}, "alice"), http.StatusOK)
		}
		held, err := rig.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = held.Rollback(context.Background()) })
		if err := store.LockOwners(t.Context(), held, store.IssueOwner(move.waiting)); err != nil {
			t.Fatal(err)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+move.issue, map[string]any{"status": move.status}, "alice")
		}()
		apitest.AwaitLockWaiters(t, rig.Database, 1)
		if _, err := held.Exec(t.Context(), `set local lock_timeout = '2s'`); err != nil {
			t.Fatal(err)
		}
		if err := store.LockOwners(t.Context(), held, store.ProjectOwner(apitest.RuleProject)); err != nil {
			t.Errorf("%s holds the project while it waits for %s: %v", move.name, move.waiting, err)
		}
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		apitest.RequireTaken(t, move.name, apitest.AwaitAnswer(t, answered, move.name), http.StatusOK)
	}
}

func TestIssueStatePublishesOneRankOrderChangeOfAProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	parent := rig.File(t, "Parent", "todo", "")
	rig.File(t, "First child", "todo", parent)
	rig.File(t, "Second child", "todo", parent)
	rig.File(t, "Another root", "todo", "")
	const changes = `select count(*) from events where project_key = $1 and type = 'project.updated' and payload->'changed' ? 'rank_order'`
	before := apitest.CountRows(t, rig.Database, changes, apitest.RuleProject)
	published, unsubscribe := rig.Deps.Events.Subscribe()
	defer unsubscribe()
	apitest.RequireTaken(t, "close the tree", apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(parent),
		map[string]any{"state": "done", "include_children": true}, "alice"), http.StatusOK)
	if err := api.ServerPublishRankOrdersForTest(testserver.DirectServer(rig.Deps), t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := apitest.CountRows(t, rig.Database, changes, apitest.RuleProject) - before; got != 1 {
		t.Errorf("a close of three issues stored %d changes of the project's rank order, want 1", got)
	}
	told := 0
	for drained := false; !drained; {
		select {
		case event := <-published:
			if event.Type == "project.updated" && event.ProjectKey != nil && *event.ProjectKey == apitest.RuleProject {
				told++
			}
		default:
			drained = true
		}
	}
	if told != 1 {
		t.Errorf("a close of three issues published %d changes of the project's rank order, want 1", told)
	}
}
