//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// checkedAdmissionRig is a daemon's queued Legion issue blocked by one done issue of its project,
// and the request that checks its admission (check_admission) at its current sequence.
type checkedAdmissionRig struct {
	testserver.TaskWorkflowRig
	key, blocker string
	sequence     int
}

func newCheckedAdmissionRig(t *testing.T) checkedAdmissionRig {
	t.Helper()
	rig := checkedAdmissionRig{TaskWorkflowRig: testserver.NewTaskWorkflowRig(t)}
	rig.key = rig.Issue.Key
	rig.blocker = testserver.NewRule7Issue(t, rig.TaskWorkflowRig, "Blocker of the checked admission")
	testserver.WriteRule7Issue(t, rig.TaskWorkflowRig, rig.blocker, map[string]any{"status": "done"})
	apitest.SeedVerifiedCloseMark(t, rig.Database, rig.blocker)
	testserver.WriteRule7Issue(t, rig.TaskWorkflowRig, rig.key, map[string]any{"status": "todo", "labels": []string{"legion"}, "blocked_by": []string{rig.blocker}})
	if before := testserver.ReadRule7(t, rig.TaskWorkflowRig, rig.key); before.Admission == nil || !before.Admission.Eligible {
		t.Fatalf("the checked admission fixture must begin eligible: %+v", before.Admission)
	}
	rig.sequence = apitest.IssueLastSeq(t, rig.Database, rig.key)
	return rig
}

// check sends the daemon's checked admission through a handler of one connection, and answers
// the channel of its answer and its backend's pid.
func (rig checkedAdmissionRig) Check(t *testing.T) (<-chan *httptest.ResponseRecorder, storetest.CurrentPID) {
	t.Helper()
	handler, pid := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(rig.Served)))
	request := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/v1/issues/" + rig.key}}),
		testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"expected_sequence": rig.sequence, "check_admission": true}}, "")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered, pid
}

// A checked admission reads its blockers at READ COMMITTED, so it must not read a blocker while a
// write of that blocker is still open. A person's reopen of the blocker is held inside its
// transaction after its locks (server.AfterIssueLoadForAPI), and the daemon's checked admission of the
// waiter is sent meanwhile: it takes the blocker's owner lock beside its own, so it waits for the
// reopen, then reads the blocker open and refuses. An admission that read the blocker without
// waiting would read it done and admit the waiter while the reopen commits. The reopen is a plain
// status write, which takes no dependency lock (TestAnAcceptanceWriteTakesTheDependencyLock).
// If this test fails because it is brittle, delete it.
func TestACheckedAdmissionWaitsForAnOpenWriteOfItsBlocker(t *testing.T) {
	rig := newCheckedAdmissionRig(t)
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	(*api.ServerAfterIssueLoadForTest(rig.Served)) = func(_ context.Context, loaded string) {
		if loaded == rig.blocker {
			once.Do(func() {
				close(held)
				<-release
			})
		}
	}
	reopened := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		reopened <- apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+rig.blocker, map[string]any{"status": "in_progress"}, "alice")
	}()
	testwait.Receive(t, "the reopen of the blocker to hold its locks", held)
	checked, pid := rig.Check(t)
	testwait.UntilBeforeAnswer(t, "the checked admission to wait for a lock the reopen holds", "the checked admission", checked, func() (int, bool) {
		var waits int
		if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from pg_locks where pid = $1 and not granted`, int(pid())).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits, waits > 0
	})
	close(release)
	apitest.WantStatus(t, "the reopen of the blocker", testwait.Receive(t, "the reopen's answer", reopened), http.StatusOK)
	refused := apitest.WantStatus(t, "the checked admission after the reopen", testwait.Receive(t, "the checked admission's answer", checked), http.StatusConflict)
	(*api.ServerAfterIssueLoadForTest(rig.Served)) = nil
	if !strings.Contains(refused.Body.String(), "ISSUE_CHANGED") {
		t.Fatalf("the checked admission refused for another reason: %s", refused.Body.String())
	}
	if got := testserver.ReadRule7(t, rig.TaskWorkflowRig, rig.key); got.Status != "todo" || got.Admission == nil || got.Admission.Eligible {
		t.Fatalf("after the refused admission the waiter is %+v / %+v, want todo and not eligible", got, got.Admission)
	}
}

// A checked admission write that Postgres ends as a deadlock (40P01) runs again, at most
// admissionDeadlockAttempts times. The test's transaction holds the blocker's owner lock; the
// checked write queues behind it while it holds the tree of its issue; the test's transaction then
// asks for that tree. Postgres breaks the cycle in the backend whose
// deadlock_timeout ends first, the one that waited first: the checked write. Its next run waits
// for the test's commit and admits. A round in which Postgres broke the cycle in the test's
// transaction instead proves nothing and runs again.
// If this test fails because it is brittle, delete it.
func TestACheckedAdmissionRunsAgainAfterADeadlock(t *testing.T) {
	rig := newCheckedAdmissionRig(t)
	ctx := context.Background()
	for round := 1; round <= 3; round++ {
		gate, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.LockOwner(ctx, gate, store.IssueOwner(rig.blocker)); err != nil {
			t.Fatal(err)
		}
		checked, pid := rig.Check(t)
		if early, answered := storetest.WaitForQueuedBehind(t, gate, pid, checked); answered {
			t.Fatalf("the checked admission answered %d before it waited for the blocker: %s", early.Code, early.Body.String())
		}
		locked := make(chan error, 1)
		go func() {
			locked <- core.LockIssueTreeForTest(ctx, gate, rig.key)
		}()
		err = testwait.Receive(t, "the test's transaction to take the issue's tree", locked)
		if err != nil {
			if !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) && !errors.Is(err, context.Canceled) {
				t.Fatalf("take the issue's tree: %v", err)
			}
			_ = gate.Rollback(ctx)
			apitest.WantStatus(t, "the checked admission of a round whose cycle Postgres broke in the test's transaction",
				testwait.Receive(t, "the checked admission's answer", checked), http.StatusOK)
			t.Logf("round %d: Postgres broke the cycle in the test's transaction; running again", round)
			continue
		}
		if err := gate.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		apitest.WantStatus(t, "the checked admission after its deadlock", testwait.Receive(t, "the checked admission's answer", checked), http.StatusOK)
		return
	}
	t.Fatal("in each of 3 rounds Postgres broke the cycle in the test's transaction, so no round reached the checked write's deadlock")
}
