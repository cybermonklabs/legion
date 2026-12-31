//go:build testhooks

package issues_test

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

type closeLockClock struct {
	clock.Clock
	locks, waits func()
}

func (c closeLockClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d != 2*time.Second {
		return c.Clock.WithTimeout(ctx, d)
	}
	c.locks()
	return context.WithCancel(ctx)
}

func (c closeLockClock) Sleep(ctx context.Context, d time.Duration) error {
	if d == 100*time.Millisecond {
		c.waits()
	}
	return c.Clock.Sleep(ctx, d)
}

func closeMeetsAHeldOwner(t *testing.T, database *store.Store, served *api.ServerForTest, issue string, waited func()) *atomic.Int64 {
	t.Helper()
	var once sync.Once
	var holder *lockstep.Hold
	waits := &atomic.Int64{}
	deps := api.ServerDepsForTest(served)
	deps.Clock = closeLockClock{
		Clock: cmp.Or[clock.Clock](deps.Clock, clock.Real()),
		locks: func() { once.Do(func() { holder = apitest.HoldKeyOwner(t, database, issue) }) },
		waits: func() {
			if holder == nil || waits.Add(1) > 1 {
				return
			}
			waited()
			holder.Release()
		},
	}
	return waits
}

func TestAVerifiedCloseThatWaitedForALockAsksAgainForALookupThatFailed(t *testing.T) {
	t.Parallel()
	rig := newExactCloseRig(t)
	rig.holdFails.Store(true)
	waits := closeMeetsAHeldOwner(t, rig.database, rig.served, rig.issue, func() {})
	before := len(rig.github.Requests())
	testserver.WantClosed(t, rig.verifiedClose(t), core.CloseOutcomeClosedForTest)
	if waits.Load() != 1 || rig.holdFails.Load() {
		t.Fatalf("premise: the close waited %d times for its locks and met the failed comparison: %t, want one wait after it", waits.Load(), !rig.holdFails.Load())
	}
	asked := map[string]int{}
	for _, request := range rig.github.Requests()[before:] {
		asked[request.Method+" "+request.Path]++
	}
	for request, got := range asked {
		most := 2
		if strings.HasSuffix(request, "/git/ref/heads/main") {
			most = 4
		}
		if got > most {
			t.Errorf("the close asked %s %d times in its two attempts, want at most %d", request, got, most)
		}
	}
	apitest.CloseCheckStatus(t, rig.database, rig.issue, "done", true)
}

func TestAVerifiedCloseThatWaitedForALockDecidesOverWhatItsNewAttemptReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, check string
		code        apicode.Code
		change      func(rig exactCloseRig)
	}{
		{name: "its exact branch lost the commit", check: "k1", code: apicode.CloseCheckPending, change: func(rig exactCloseRig) {
			moved := apitest.NewHeadCommit
			rig.head.Store(&moved)
		}},
		{name: "its CI job failed", check: "k3", code: apicode.CloseCheckFailed, change: func(rig exactCloseRig) {
			rig.runs.Set(apitest.HeadCommit, apitest.CompletedRun(21, apitest.CiCheckRun, "failure"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newExactCloseRigOf(t, false, apitest.NewCheckRunsFake())
			waits := closeMeetsAHeldOwner(t, rig.database, rig.served, rig.issue, func() { tc.change(rig) })
			testserver.WantCloseRefused(t, rig.verifiedClose(t), tc.code, tc.check)
			if waits.Load() != 1 {
				t.Fatalf("premise: the close waited %d times for its locks, want once", waits.Load())
			}
			apitest.CloseCheckStatus(t, rig.database, rig.issue, "triage", false)
		})
	}
}

func newFailingComparisonRig(t *testing.T, project string) testserver.CloseRig {
	t.Helper()
	var fails atomic.Bool
	rig := newDocumentCloseRig(t, project, apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseRepo + "/compare/{basehead}", Handler: func(w http.ResponseWriter, _ *http.Request) {
		if fails.CompareAndSwap(true, false) {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"Bad Gateway"}`)
			return
		}
		fmt.Fprint(w, `{"status":"behind"}`)
	}})
	rig.ProtectedMerge(t, 70)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	apitest.SeedExec(t, rig.Database, "forget the branch answers the reads before the close stored", `delete from branch_commits`)
	(*api.ServerBranchesForTest(rig.Served)) = delivery.Branches{}
	fails.Store(true)
	return rig
}

func TestADaemonsCheckedCloseThatADeadlockEndedAsksAgainForALookupThatFailed(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"VCGC", "VCGD", "VCGE"} {
		rig := newFailingComparisonRig(t, project)
		apitest.RequireTaken(t, "queue the issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+rig.Issue,
			map[string]any{"status": "todo", "labels": []string{"legion"}}, "alice"), http.StatusOK)
		request := rig.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPatch, Pattern: "/api/v1/issues/" + rig.Issue}}),
			testserver.TourRequest{As: rig.Daemon, Body: map[string]any{"status": "done", "check_admission": true, "expected_sequence": rig.Revision(t)}}, "")
		gate := apitest.HoldKeyOwner(t, rig.Database, rig.Issue)
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- rig.Serve(request) }()
		storetest.WaitForLockWaiters(t, gate.Tx, 1)
		err := core.LockIssueTreeForTest(t.Context(), gate.Tx, rig.Issue)
		gate.Release()
		response := testwait.Receive(t, "the close whose transaction is part of a deadlock", answered)
		if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			t.Logf("Postgres broke the cycle in the test's transaction, so %s proves nothing", project)
			continue
		}
		if err != nil {
			t.Fatalf("take the issue's tree: %v", err)
		}
		apitest.RequireTaken(t, "the close after its deadlock", response, http.StatusOK)
		return
	}
	t.Fatal("Postgres broke each cycle in the test's transaction, so no close was ended by a deadlock")
}

func TestACloseThatWaitedForABoardRankAsksAgainForALookupThatFailed(t *testing.T) {
	t.Parallel()
	rig := newFailingComparisonRig(t, "VCGF")
	cards := &apitest.CrossRankRig{T: t, H: rig.Handler, Db: rig.Database, Projects: map[string]bool{}}
	after, before := cards.Issue("AA", "M", 1), cards.Issue("AA", "M", 2)
	holder := &lockstep.Hold{Name: "the board rank of AA"}
	lockstep.Begin(t, rig.Database, holder)
	if err := boardrank.Lock(t.Context(), holder.Tx, "AA"); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+rig.Issue,
			map[string]any{"status": "done", "rank": map[string]string{"after": after, "before": before}}, "alice")
	}()
	storetest.WaitForLockWaiters(t, holder.Tx, 1)
	holder.Release()
	apitest.RequireTaken(t, "the close once the board rank is free", testwait.Receive(t, "the close that also moves", answered), http.StatusOK)
	if rig.Status(t) != "done" {
		t.Errorf("after the close %s is %s, want done", rig.Issue, rig.Status(t))
	}
}

func TestAVerifiedCloseRefusesItsRequestIDThatAnotherCloseTookWhileItRead(t *testing.T) {
	t.Parallel()
	rig := newDocumentCloseRig(t, "VCGG")
	rig.ProtectedMerge(t, 70)
	request, current := uuid.NewString(), rig.Revision(t)
	var overtaken atomic.Bool
	(*api.ServerResultsPrefetchedForTest(rig.Served)) = func() {
		if overtaken.CompareAndSwap(false, true) {
			testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, request, current-1), apicode.CloseRevisionStale)
		}
	}
	testserver.WantCloseError(t, rig.Close(t, rig.Daemon, request, current), apicode.CloseRequestReused)
	if !overtaken.Load() {
		t.Fatal("premise: the close read no checks, so no other close overtook it")
	}
	if records := rig.CloseRecords(t); records != 1 || rig.Status(t) == "done" {
		t.Errorf("the two closes left %d records and status %s, want the first answer alone and the issue open", records, rig.Status(t))
	}
}
