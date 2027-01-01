//go:build testhooks

package issuestate_test

import (
	"cmp"
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

const (
	closeTurnOlder  = "5f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
	closeTurnBranch = "5f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
	closeTurnLanded = "5f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f"
	closeTurnMerge  = "5f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f"
	closeTurnLater  = "5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f"
)

type turningCloseRig struct {
	testserver.CloseRig
	pulls      *atomic.Pointer[string]
	landed     *atomic.Bool
	lacksMerge *atomic.Bool
}

// newTurningCloseRig is an issue whose checks pass until GitHub answers otherwise. k1 passed at
// the head of its merged pull request and, earlier, at closeTurnOlder, a commit of no pull request
// until pulls names one. d1 passed on main and then failed at closeTurnLanded, a commit that holds
// the merge and is not on main until landed. closeTurnLater holds the merge and is on main. While
// lacksMerge is set, GitHub answers that main lacks the merge commit.
func newTurningCloseRig(t *testing.T, project string) turningCloseRig {
	t.Helper()
	return newTurningCloseRigOf(t, project, apitest.CloseDocumentCheck)
}

func newTurningCloseRigOf(t *testing.T, project, document string) turningCloseRig {
	t.Helper()
	rig := turningCloseRig{pulls: &atomic.Pointer[string]{}, landed: &atomic.Bool{}, lacksMerge: &atomic.Bool{}}
	rig.CloseRig = testserver.NewCloseRig(t, project, closeCommitList,
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, r *http.Request) {
			if pulls := rig.pulls.Load(); pulls != nil && r.PathValue("sha") == closeTurnOlder {
				fmt.Fprint(w, *pulls)
				return
			}
			fmt.Fprint(w, `[]`)
		}},
		apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseRepo + "/compare/{basehead}", Handler: func(w http.ResponseWriter, r *http.Request) {
			status := "diverged"
			switch r.PathValue("basehead") {
			case closeTurnLanded + "..." + apitest.MergeCommit, closeTurnLater + "..." + apitest.MergeCommit, "main..." + closeTurnLater:
				status = "behind"
			case "main..." + apitest.MergeCommit:
				if !rig.lacksMerge.Load() {
					status = "behind"
				}
			case "main..." + closeTurnLanded:
				if rig.landed.Load() {
					status = "behind"
				}
			}
			fmt.Fprintf(w, `{"status":%q}`, status)
		}})
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.ApproveVerification(t, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+document)
	rig.ProtectedMerge(t, 70)
	rig.Record(t, "k1", "pass", closeTurnOlder)
	rig.Record(t, "k1", "pass", apitest.HeadCommit)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	rig.Record(t, "d1", "pass", apitest.MergeCommit)
	rig.Record(t, "d1", "fail", closeTurnLanded)
	rig.forgetsReads(t)
	return rig
}

func (rig turningCloseRig) forgetsReads(t *testing.T) {
	t.Helper()
	testserver.AwaitBackgroundWrites(t, rig.Served)
	apitest.SeedExec(t, rig.Database, "forget the branch answers the reads before the close stored", `delete from branch_commits`)
	(*api.ServerBranchesForTest(rig.Served)) = delivery.Branches{}
	testserver.ForgetCommitPullReads(t, rig.Served)
}

func (rig turningCloseRig) namesPulls(pulls ...string) {
	answer := "[" + strings.Join(pulls, ",") + "]"
	rig.pulls.Store(&answer)
}

func (rig turningCloseRig) openPull(number int, issue string) string {
	return strings.Trim(apitest.OpenPullAt(number, issue)(apitest.CloseRepo, closeTurnBranch), "[]")
}

func (rig turningCloseRig) mergedPull(t *testing.T, number int, issue string) string {
	t.Helper()
	pull, err := json.Marshal(apitest.AfterMergePull(issue, number, closeTurnBranch, "legion/x", "main", closeTurnMerge, "2026-12-30T12:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	return string(pull)
}

func (rig turningCloseRig) retractsOlderPass(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "another request retracts the older pass of d1", `
		insert into check_result_retractions (result_id, reason, actor)
		select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
		from check_results where issue_key = $1 and check_block_id = 'd1' order by created_at, id limit 1
	`, rig.Issue)
}

func (rig turningCloseRig) storedNos(t *testing.T) int64 {
	t.Helper()
	return apitest.CountRows(t, rig.Database, `select count(*) from branch_commits where sha = $1 and not on_branch`, closeTurnLanded)
}

func TestARepeatOfAVerifiedCloseTakesWhatGitHubAnswersByThen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		before, turns func(t *testing.T, rig turningCloseRig, other string)
		refused       apicode.Code
		names         string
	}{
		{name: "a pull request opened where there was none", project: "VCHA", refused: apicode.CloseCheckPending, names: "k1",
			turns: func(_ *testing.T, rig turningCloseRig, _ string) { rig.namesPulls(rig.openPull(91, rig.Issue)) }},
		{name: "a pull request opened beside another issue's", project: "VCHB", refused: apicode.CloseCheckPending, names: "k1",
			before: func(_ *testing.T, rig turningCloseRig, other string) { rig.namesPulls(rig.openPull(92, other)) },
			turns: func(_ *testing.T, rig turningCloseRig, other string) {
				rig.namesPulls(rig.openPull(92, other), rig.openPull(91, rig.Issue))
			}},
		{name: "a merged pull request credited to the issue", project: "VCHK", refused: apicode.CloseCheckPending, names: "k1",
			before: func(t *testing.T, rig turningCloseRig, other string) { rig.namesPulls(rig.mergedPull(t, 93, other)) },
			turns:  func(t *testing.T, rig turningCloseRig, _ string) { rig.namesPulls(rig.mergedPull(t, 93, rig.Issue)) }},
		{name: "a commit landed", project: "VCHC", refused: apicode.CloseCheckFailed, names: "d1 (no, fail)",
			turns: func(_ *testing.T, rig turningCloseRig, _ string) { rig.landed.Store(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTurningCloseRig(t, tc.project)
			other := apitest.CreateOutcomeIssue(t, rig.Handler, rig.Project, "The issue of another pull request at the commit")
			if tc.before != nil {
				tc.before(t, rig, other)
			}
			confirmations := countVerifiedCloseConfirmations(rig.CloseRig, func() {
				tc.turns(t, rig, other)
				rig.retractsOlderPass(t)
			})
			testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), tc.refused, tc.names)
			if confirmations.Load() == 0 {
				t.Error("premise: the close confirmed no read, so none went stale")
			}
			if rig.Status(t) == "done" {
				t.Errorf("the refused close closed %s", rig.Issue)
			}
		})
	}
}

func TestARepeatOfACheckRefusalClosesOnceStorageHoldsTheBranchAnswer(t *testing.T) {
	t.Parallel()
	rig := newTurningCloseRig(t, "VCHM")
	rig.lacksMerge.Store(true)
	request, revision := uuid.NewString(), rig.Revision(t)
	refused := rig.Close(t, rig.Daemon, request, revision)
	testserver.WantCloseRefused(t, refused, apicode.CloseCheckPending, "d1")
	rig.lacksMerge.Store(false)
	rig.forgetsReads(t)
	closeCheckRefuseWrites(t, rig.Database, "branch_commits", "true")
	confirmations := countVerifiedCloseConfirmations(rig.CloseRig, nil)
	if again := rig.Close(t, rig.Daemon, request, revision); !sameCloseRecord(again, refused) {
		t.Errorf("the repeat whose branch answer storage lacks answered %d %s, want the first refusal %s", again.Code, again.Body, refused.Body)
	}
	if confirmations.Load() == 0 {
		t.Error("premise: the repeat confirmed no read, so GitHub's answers did not let it pass")
	}
	if records := rig.CloseRecords(t); records != 1 || rig.Status(t) == "done" || rig.Events(t, "issue.closed") != 0 || rig.Revision(t) != revision {
		t.Fatalf("the unconfirmed repeat left %s %s at revision %d with %d close records, want it open at %d with the first one", rig.Issue, rig.Status(t), rig.Revision(t), records, revision)
	}
	apitest.SeedExec(t, rig.Database, "take the branch answers again", `drop trigger refuse_branch_commits_write on branch_commits`)
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, request, revision), core.CloseOutcomeClosedForTest)
	if records := rig.CloseRecords(t); records != 1 || rig.Events(t, "issue.closed") != 1 {
		t.Errorf("the repeat that closed left %d close records and %d issue.closed events, want one of each", records, rig.Events(t, "issue.closed"))
	}
}

// A PATCH marks a commit as looked up when it stores what GitHub answered there, so its repeat asks
// for that commit no more than a later close does.
func TestARepeatOfAPatchTakesTheLookupThatItsFirstAttemptStored(t *testing.T) {
	t.Parallel()
	rig := newTurningCloseRig(t, "VCHL")
	confirmations := countVerifiedCloseConfirmations(rig.CloseRig, func() {
		rig.namesPulls(rig.openPull(91, rig.Issue))
		rig.retractsOlderPass(t)
	})
	apitest.RequireTaken(t, "the PATCH whose first attempt was stale", closeRequestClose(t, rig.Handler, rig.Issue, closeRequestPaths[0]), http.StatusOK)
	if got := confirmations.Load(); got < 2 {
		t.Errorf("the close confirmed %d reads, want one that went stale and another", got)
	}
}

func TestALaterCloseAsksWhetherACommitLandedSinceAVerifiedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		refused       func(t *testing.T, rig turningCloseRig)
	}{
		{name: "by a verified close", project: "VCHD", refused: func(t *testing.T, rig turningCloseRig) {
			testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckFailed, "d1 (no, fail)")
		}},
		{name: "by a PATCH", project: "VCHE", refused: func(t *testing.T, rig turningCloseRig) {
			answer := closeRequestClose(t, rig.Handler, rig.Issue, closeRequestPaths[0])
			apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "d1 (no, fail)")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTurningCloseRig(t, tc.project)
			var confirmations atomic.Int64
			(*api.ServerCloseConfirmingForTest(rig.Served)) = func(context.Context, string) func() {
				if confirmations.Add(1)%2 == 1 {
					rig.retractsOlderPass(t)
				} else {
					apitest.SeedExec(t, rig.Database, "the retraction goes again", `delete from check_result_retractions`)
				}
				return nil
			}
			testserver.WantCloseError(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.IssueChecksChanged)
			if got := confirmations.Load(); got != issuekit.CloseCheckAttempts {
				t.Fatalf("premise: the first close confirmed %d reads, want each of its %d", got, issuekit.CloseCheckAttempts)
			}
			(*api.ServerCloseConfirmingForTest(rig.Served)) = nil
			if got := rig.storedNos(t); got != 0 {
				t.Errorf("the verified close stored %d answers that main lacks %s, want none", got, closeTurnLanded)
			}
			rig.landed.Store(true)
			tc.refused(t, rig)
			if rig.Status(t) == "done" {
				t.Errorf("the refused close closed %s", rig.Issue)
			}
		})
	}
}

func TestAVerifiedCloseCountsALandingThatIsStoredAfterItsRead(t *testing.T) {
	t.Parallel()
	rig := newTurningCloseRig(t, "VCHF")
	confirmations := countVerifiedCloseConfirmations(rig.CloseRig, func() {
		apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseRepo, "main", closeTurnLanded, true)
	})
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseCheckFailed, "d1 (no, fail)")
	if confirmations.Load() == 0 {
		t.Error("premise: the close confirmed no read, so no landing was stored after one")
	}
	if rig.Status(t) == "done" {
		t.Errorf("the refused close closed %s", rig.Issue)
	}
}

func TestOnlyAVerifiedCloseRestsOnACommitOffItsBranchThatStorageLacks(t *testing.T) {
	t.Parallel()
	refusing := func(t *testing.T, project string) turningCloseRig {
		rig := newTurningCloseRig(t, project)
		closeCheckRefuseWrites(t, rig.Database, "branch_commits", "not new.on_branch")
		return rig
	}
	t.Run("verified", func(t *testing.T) {
		t.Parallel()
		rig := refusing(t, "VCHG")
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
	})
	for index, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			rig := refusing(t, []string{"VCHH", "VCHI", "VCHJ"}[index])
			apitest.CloseCheckRefusal(t, closeRequestClose(t, rig.Handler, rig.Issue, path), http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", "Retry the close")
			if rig.Status(t) == "done" {
				t.Errorf("the refused close closed %s", rig.Issue)
			}
		})
	}
}

func TestARepeatOfACloseTakesAMergeWhoseCreditMovedToItsIssue(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			pulls := &apitest.MergedOrderPulls{Pulls: map[string]map[string]any{}}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main",
				closeRequestDiverged, closeCommitList, apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: pulls.Serve}))
			issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A merge whose credit moves while the issue closes").Key
			other := apitest.CreateOutcomeIssue(t, handler, "CLOSE", "The issue that the merge credits at first")
			apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			pulls.Set(70, apitest.MergedPull(issue, 70, apitest.MergedOrderF70, apitest.MergedOrderM70, apitest.MergedOrderT1))
			pulls.Set(71, apitest.MergedPull(other, 71, apitest.MergedOrderF71, apitest.MergedOrderM71, apitest.MergedOrderT2))
			apitest.WriteMergeWithNoTime(t, database, 70, apitest.MergedOrderF70, issue)
			apitest.WriteMergeWithNoTime(t, database, 71, apitest.MergedOrderF71, issue)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.MergedOrderF70)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.MergedOrderF70)
			apitest.RefuseHeadWrites(t, database, 71)
			var confirmations atomic.Int64
			(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
				if confirmations.Add(1) == 1 {
					pulls.Set(71, apitest.MergedPull(issue, 71, apitest.MergedOrderF71, apitest.MergedOrderM71, apitest.MergedOrderT2))
					apitest.SeedExec(t, database, "storage takes pull request 71 again", `
						create or replace function refuse_head_write() returns trigger language plpgsql as $$ begin return new; end $$
					`)
					apitest.SeedExec(t, database, "another request retracts the older pass", `
						insert into check_result_retractions (result_id, reason, actor)
						select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
						from check_results where issue_key = $1 order by created_at, id limit 1
					`, issue)
				}
				return nil
			}
			apitest.CloseCheckRefusal(t, closeRequestClose(t, handler, issue, path), http.StatusConflict, apitest.CloseCheckNotPassing, "k1")
			if confirmations.Load() == 0 {
				t.Fatal("premise: the close confirmed no read, so its credit never moved")
			}
			apitest.CloseCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestAStatusChangeWhoseEveryReadIsStaleAnswersItsNewestRefusal(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged))
	issue := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "Another write changes what refuses each read").Key
	apitest.CloseCheckDocument(t, handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary))
	merged := apitest.CloseCheckStoredMerge(t, database, issue)
	var confirmations atomic.Int64
	(*api.ServerCloseConfirmingForTest(served)) = func(context.Context, string) func() {
		if confirmations.Add(1) == 1 {
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", merged)
		}
		testserver.CloseCheckResult(t, handler, issue, "k2", "fail", merged)
		return nil
	}
	answer := closeRequestClose(t, handler, issue, closeRequestPaths[1])
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, "k2 (no, fail)")
	if body := answer.Body.String(); strings.Contains(body, "k1") {
		t.Errorf("after %d stale reads the refusal still names k1, which passed since the first one: %s", confirmations.Load(), body)
	}
}
