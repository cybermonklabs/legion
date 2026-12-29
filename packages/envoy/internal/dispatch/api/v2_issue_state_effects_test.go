package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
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
			rig := newLegionStatusRig(t)
			seedProject(t, rig.brokerTokenRig, legionOtherProject, "Other")
			root := rig.issueIn(t, brokerTestProject, "", "in_progress", "legion")
			child := rig.issueIn(t, legionOtherProject, root, "in_progress", "legion")
			grandchild := rig.issueIn(t, brokerTestProject, child, "icebox", "legion")
			done := rig.issueIn(t, brokerTestProject, child, "done", "legion")
			body := map[string]any{"state": "backlog"}
			if tc.unlink {
				body["unlink_children"] = true
			}
			if tc.reasoned {
				body["reason"] = "Parked until the vendor answers."
			}
			requireTaken(t, "park the root", rig.asPerson(t, http.MethodPut, issueStatePath(root), body), http.StatusOK)

			notices := stopNotices(t, rig)
			checkBacklogNotices(t, root, notices, stopNoticeCase{
				name: "descendants", want: map[string]int{child: tc.stopped, grandchild: tc.stopped, done: 0},
			})
			var parked int64
			if err := rig.database.Pool.QueryRow(t.Context(), `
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
	rig := newRuleRig(t, true)
	createTestProject(t, rig.handler, waitingProject)
	parent := rig.file(t, "Parent", "in_progress", "")
	blocker := rig.file(t, "Blocker", "in_progress", parent)
	waiting := rig.fileIn(t, waitingProject, "Waits for the blocker", "todo", "")
	above := rig.fileIn(t, waitingProject, "Waits for the parent", "todo", "")
	second := rig.file(t, "Second blocker", "in_progress", parent)
	for key, on := range map[string][]string{waiting: {blocker, second}, above: {parent}} {
		requireTaken(t, "link "+key, dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"blocked_by": on}, "alice"), http.StatusOK)
	}
	notices := func(key string) int64 {
		return countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = $2`, key, model.IssueEligibilityChangedEventType)
	}
	put := func(what, key string, body map[string]any) {
		t.Helper()
		requireTaken(t, what, dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(key), body, "alice"), http.StatusOK)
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
}

func TestAPatchedCloseLocksTheIssuesThatWaitForItBeforeTheProject(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	parent := rig.file(t, "Parent", "in_progress", "")
	blocker := rig.file(t, "Blocker", "in_progress", parent)
	waits := func(on string) string {
		waiting := rig.file(t, "Waits for "+on, "todo", "")
		requireTaken(t, "link "+waiting, dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+waiting,
			map[string]any{"blocked_by": []string{on}}, "alice"), http.StatusOK)
		return waiting
	}
	for _, move := range []struct{ name, issue, waiting, status string }{
		{"a close", blocker, waits(blocker), "done"},
		{"a reopen that reopens its parent", blocker, waits(parent), "todo"},
	} {
		if move.status == "todo" {
			requireTaken(t, "close the parent", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+parent,
				map[string]any{"status": "done"}, "alice"), http.StatusOK)
		}
		held, err := rig.database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = held.Rollback(context.Background()) })
		if err := store.LockOwners(t.Context(), held, store.IssueOwner(move.waiting)); err != nil {
			t.Fatal(err)
		}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+move.issue, map[string]any{"status": move.status}, "alice")
		}()
		awaitLockWaiters(t, rig.database, 1)
		if _, err := held.Exec(t.Context(), `set local lock_timeout = '2s'`); err != nil {
			t.Fatal(err)
		}
		if err := store.LockOwners(t.Context(), held, store.ProjectOwner(ruleProject)); err != nil {
			t.Errorf("%s holds the project while it waits for %s: %v", move.name, move.waiting, err)
		}
		if err := held.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireTaken(t, move.name, awaitAnswer(t, answered, move.name), http.StatusOK)
	}
}

func TestIssueStatePublishesOneRankOrderChangeOfAProject(t *testing.T) {
	t.Parallel()
	rig := newRuleRig(t, true)
	parent := rig.file(t, "Parent", "todo", "")
	rig.file(t, "First child", "todo", parent)
	rig.file(t, "Second child", "todo", parent)
	rig.file(t, "Another root", "todo", "")
	const changes = `select count(*) from events where project_key = $1 and type = 'project.updated' and payload->'changed' ? 'rank_order'`
	before := countRows(t, rig.database, changes, ruleProject)
	published, unsubscribe := rig.deps.Events.Subscribe()
	defer unsubscribe()
	requireTaken(t, "close the tree", dispatchRequest(t, rig.handler, http.MethodPut, issueStatePath(parent),
		map[string]any{"state": "done", "include_children": true}, "alice"), http.StatusOK)
	if got := countRows(t, rig.database, changes, ruleProject) - before; got != 1 {
		t.Errorf("a close of three issues stored %d changes of the project's rank order, want 1", got)
	}
	told := 0
	for drained := false; !drained; {
		select {
		case event := <-published:
			if event.Type == "project.updated" && event.ProjectKey != nil && *event.ProjectKey == ruleProject {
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

func TestAReportStepKeepsADecisionOfItsOwn(t *testing.T) {
	f := newReportProviderReplayFixture(t, settlementPull+3, http.StatusNotFound)
	key, invocation := uuid.NewString(), "report-invocation-"+uuid.NewString()
	requireRefused(t, f.serve(f.request(t, key)), http.StatusConflict, "RUN_REPORT_CONFLICT")
	f.checkKeptRefusals(t, key, 1)

	f.answerPull(http.StatusOK)
	step := func() *http.Request {
		request := f.request(t, key)
		request.Header.Set(contracts.DispatchInvocationIDHeader, invocation)
		request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
		return request
	}
	first := wantStatus(t, "a step with the text of the refused plain key", f.serve(step()), http.StatusOK)
	receipt := decodeBody[report.Receipt](t, first)
	if replayed(first) || receipt.Status != report.Accepted {
		t.Fatalf("the step answered %s with headers %v, want an acceptance of its own", first.Body, first.Header())
	}
	again := wantStatus(t, "repeat the step", f.serve(step()), http.StatusOK)
	if !replayed(again) || again.Header().Get(contracts.IdempotencyKeyHeader) != key ||
		decodeBody[report.Receipt](t, again).ID != receipt.ID {
		t.Errorf("the repeated step answered %s with headers %v, want its receipt %s under its own key", again.Body, again.Header(), receipt.ID)
	}
	plain := f.serve(f.request(t, key))
	requireRefused(t, plain, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if !replayed(plain) {
		t.Errorf("the plain key lost its kept refusal: %v", plain.Header())
	}
}
