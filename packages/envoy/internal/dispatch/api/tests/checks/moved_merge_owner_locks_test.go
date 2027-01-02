//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

func (rig movedMergeRig) storeUncreditedMerge(t *testing.T) {
	t.Helper()
	merged, repo := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC), movedMergeRepo
	const title, url = "feat: the work", "https://github.com/" + movedMergeRepo + "/pull/71"
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: repo, Number: movedMergePull, HeadSHA: apitest.TaskWorkflowHead, HeadRef: "topic", VerifiedHeadRepository: repo, BaseRef: "main",
		State: "merged", MergeCommitSHA: strings.Repeat("9b", 20), MergedAt: &merged, AttributionSource: "none", AttributionComplete: true,
		Title: title, URL: url, EventAt: &merged, CheckedAt: &merged,
	})); err != nil {
		t.Fatalf("store the merged pull request without an issue: %v", err)
	}
	if err := delivery.UpsertPullRequest(t.Context(), rig.Database.Pool, delivery.DeliveryPullRequest{
		Repo: repo, Number: movedMergePull, Title: title, URL: url, Author: "octocat", CreatedAt: &merged, MergedAt: &merged,
		Attribution: &delivery.AttributionInputs{BranchKeys: []string{rig.blocker}, HeadRepo: &repo},
	}); err != nil {
		t.Fatalf("store the inputs that credit the pull request to %s: %v", rig.blocker, err)
	}
}

func (rig movedMergeRig) holdMove(t *testing.T) (pid uint32, moved <-chan error, release func()) {
	t.Helper()
	held, proceed := make(chan uint32, 1), make(chan struct{})
	release = sync.OnceFunc(func() { close(proceed) })
	readsFinalizedUnderItsLocks := func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, delivery.FinalizedEventType) && !strings.Contains(data.SQL, "given(repo, number, issue_key)")
	}
	gate := storetest.NewStatementGate()
	gate.Arm(readsFinalizedUnderItsLocks, func(_ context.Context, conn *pgx.Conn) {
		held <- conn.PgConn().PID()
		<-proceed
	})
	pool := storetest.Traced(t, rig.Database.Pool, gate, nil)
	t.Cleanup(release)
	limits := pool.TurnLimits()
	limits.GiveWay = -1
	pool.SetTurnLimitsForTest(limits)
	ended := make(chan error, 1)
	go func() {
		_, err := delivery.NewAttributor().AttributePullRequests(context.Background(), pool, api.ServerDepsForTest(rig.Served).Events, delivery.AttributionResolveBatch)
		ended <- err
	}()
	select {
	case pid = <-held:
	case err := <-ended:
		t.Fatalf("the move ended (%v) before it read which issues the merge makes ready", err)
	}
	return pid, ended, release
}

func TestAMovedMergeEndsBesideAWriteOfItsIssueAndTheWaiter(t *testing.T) {
	for _, tc := range []struct {
		name, blockerStatus, what, refused string
		request                            func(*testing.T, movedMergeRig) *http.Request
	}{
		{name: "a close of the issue that the merge moves to", what: "the close", request: func(t *testing.T, rig movedMergeRig) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v2/issues/"+rig.blocker, map[string]any{"status": "done"}, "alice")
		}},
		{name: "a checked admission of the issue that waits for it", blockerStatus: "done", what: "the admission", refused: "ISSUE_CHANGED", request: func(t *testing.T, rig movedMergeRig) *http.Request {
<<<<<<< 4ed2100ed8ec8c0fc1821a65c70630d6beea8f14
			return rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/v2/issues/" + rig.waiter}}),
=======
			return rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/v1/issues/" + rig.waiter}}),
>>>>>>> 7d74987e09d8
				testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"expected_sequence": apitest.IssueLastSeq(t, rig.Database, rig.waiter), "check_admission": true}}, "")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newMovedMergeRig(t, tc.blockerStatus)
			request := tc.request(t, rig)
			handler, requestPID := testserver.OneConnectionHandler(t, *api.ServerDepsForTest(rig.Served))
			movePID, moved, release := rig.holdMove(t)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			if early, ended := storetest.WaitForQueuedBehindBackend(t, rig.Database, movePID, requestPID, answered); ended {
				t.Fatalf("%s answered %d before it waited for the move: %s", tc.what, early.Code, early.Body.String())
			}
			release()

			if err := testwait.Receive(t, "the move", moved); store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
				t.Errorf("the move held %s and waited for %s, which %s held: %v", rig.blocker, rig.waiter, tc.what, err)
			} else if err != nil {
				t.Errorf("the move: %v", err)
			}
			if answer := testwait.Receive(t, "the answer of "+tc.what, answered); tc.refused != "" {
				apitest.RequireRefused(t, answer, http.StatusConflict, tc.refused)
			} else {
				apitest.WantStatus(t, tc.what, answer, http.StatusOK)
			}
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
