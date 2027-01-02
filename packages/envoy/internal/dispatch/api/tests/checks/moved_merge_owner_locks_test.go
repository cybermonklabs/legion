//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	movedMergeRepo = "acme/widgets"
	movedMergePull = 71
)

type movedMergeRig struct {
	testserver.TaskWorkflowRig
	waiter, blocker string
}

func newMovedMergeRig(t *testing.T, blockerStatus string) movedMergeRig {
	t.Helper()
	rig := movedMergeRig{TaskWorkflowRig: testserver.NewTaskWorkflowRig(t)}
	rig.ServeRepositoryRead(movedMergeRepo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), movedMergeRepo)
	rig.waiter = testserver.NewRule7Issue(t, rig.TaskWorkflowRig, "The first of the two in the order of the locks")
	rig.blocker = testserver.NewRule7Issue(t, rig.TaskWorkflowRig, "The second of the two in the order of the locks")
	var inOrder bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select hashtext($1) < hashtext($2)`,
		store.IssueOwner(rig.waiter).LockKey(), store.IssueOwner(rig.blocker).LockKey()).Scan(&inOrder); err != nil {
		t.Fatalf("read the order of the two issues' locks: %v", err)
	}
	if !inOrder {
		rig.waiter, rig.blocker = rig.blocker, rig.waiter
	}
	if blockerStatus != "" {
		testserver.WriteRule7Issue(t, rig.TaskWorkflowRig, rig.blocker, map[string]any{"status": blockerStatus})
	}
	testserver.WriteRule7Issue(t, rig.TaskWorkflowRig, rig.waiter,
		map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{rig.blocker}})
	rig.storeUncreditedMerge(t)
	return rig
}

func (rig movedMergeRig) mergedHead(title string, at time.Time) delivery.PullRequestHead {
	merged, repo := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), movedMergeRepo
	return apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: repo, Number: movedMergePull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "topic", VerifiedHeadRepository: repo, BaseRef: "main",
		State: "merged", MergeCommitSHA: strings.Repeat("9b", 20), MergedAt: &merged, AttributionSource: "none", AttributionComplete: true,
		Title: title, URL: "https://github.com/" + movedMergeRepo + "/pull/71", EventAt: &at, CheckedAt: &at,
	})
}

func (rig movedMergeRig) storeUncreditedMerge(t *testing.T) {
	t.Helper()
	merged := rig.mergedHead("feat: the work", time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC))
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, merged); err != nil {
		t.Fatalf("store the merged pull request without an issue: %v", err)
	}
}

func (rig movedMergeRig) startMove(t *testing.T) (pid uint32, moved <-chan error) {
	t.Helper()
	read := make(chan uint32, 1)
	gate := storetest.NewStatementGate()
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, delivery.FinalizedEventType)
	},
		func(_ context.Context, conn *pgx.Conn) { read <- conn.PgConn().PID() })
	pool := storetest.Traced(t, rig.Database.Pool, gate, nil)
	limits := pool.TurnLimits()
	limits.GiveWay, limits.Partial, limits.Hold = -1, time.Minute, time.Minute
	pool.SetTurnLimitsForTest(limits)
	ended := make(chan error, 1)
	go func() {
		edited := rig.mergedHead(rig.blocker+": the work", time.Date(2026, 12, 3, 1, 0, 0, 0, time.UTC))
		edited.IssueKey, edited.AttributionSource, edited.AttributionReason = &rig.blocker, "title_body", rig.blocker+" mentioned in the title"
		ended <- delivery.UpsertPullRequestHead(context.Background(), pool, api.ServerDepsForTest(rig.Served).Events, edited)
	}()
	select {
	case pid = <-read:
	case err := <-ended:
		t.Fatalf("the move ended (%v) before it read which issues the merge makes ready", err)
	}
	return pid, ended
}

// TestAMovedMergeEndsBesideAWriteOfItsIssueAndTheWaiter: a third transaction holds the lock of the issue that waits. A
// write of both issues queues behind it, and then the move of the merge. A move that locked the merge's issue before it
// read the waiter would hold what the write needs next, and the two would end in a deadlock.
func TestAMovedMergeEndsBesideAWriteOfItsIssueAndTheWaiter(t *testing.T) {
	for _, tc := range []struct {
		name, blockerStatus, what string
		request                   func(*testing.T, movedMergeRig) *http.Request
	}{
		{name: "a close of the issue that the merge moves to", what: "the close", request: func(t *testing.T, rig movedMergeRig) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+rig.blocker, map[string]any{"status": "done"}, "alice")
		}},
		{name: "a checked admission of the issue that waits for it", blockerStatus: "done", what: "the admission", request: func(t *testing.T, rig movedMergeRig) *http.Request {
			return rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/v1/issues/" + rig.waiter}}),
				testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"expected_sequence": apitest.IssueLastSeq(t, rig.Database, rig.waiter), "check_admission": true}}, "")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newMovedMergeRig(t, tc.blockerStatus)
			request := tc.request(t, rig)
			handler, requestPID := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(rig.Served))
			hold := apitest.HoldKeyOwner(t, rig.Database, rig.waiter)
			answered := apitest.StartResultRequest(handler, request)
			if answer, early := storetest.WaitForQueuedBehind(t, hold.Tx, requestPID, answered); early {
				t.Fatalf("%s did not wait for %s: %d %s", tc.what, hold.Name, answer.Code, answer.Body)
			}
			movePID, moved := rig.startMove(t)
			if err, early := storetest.WaitForQueuedBehind(t, hold.Tx, movePID, moved); early {
				t.Fatalf("the move did not wait for %s: %v", hold.Name, err)
			}
			hold.Release()

			if err := testwait.Receive(t, "the move", moved); store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
				t.Errorf("the move held %s and waited for %s, which %s held: %v", rig.blocker, rig.waiter, tc.what, err)
			} else if err != nil {
				t.Errorf("the move: %v", err)
			}
			answer := testwait.Receive(t, "the answer of "+tc.what, answered)
			apitest.WantStatus(t, tc.what, answer, http.StatusOK)
			if t.Failed() {
				return
			}
			var credited string
			var notices int
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select coalesce(h.issue_key, 'no issue'), (select count(*) from events where issue_key = $3 and type = 'issue.eligibility_changed' and actor->>'id' = $4)
				from pull_request_heads h where h.repo = $1 and h.number = $2`,
				movedMergeRepo, movedMergePull, rig.waiter, delivery.FinalizedEventActor.ID).Scan(&credited, &notices); err != nil {
				t.Fatalf("read what the move wrote: %v", err)
			}
			if credited != rig.blocker || notices != 1 {
				t.Errorf("the move credits the merge to %s and tells %s of it %d times, want %s and once", credited, rig.waiter, notices, rig.blocker)
			}
		})
	}
}
