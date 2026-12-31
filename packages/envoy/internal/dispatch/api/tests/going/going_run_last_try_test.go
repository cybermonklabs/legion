//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheLastTryGivesEachChangeItsRetriesAndItsFinalCall(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	keys := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work"), w.FileIssue(t, "Pier work")}
	path := w.ApproveAll(t, "close the three", keys...)
	w.LastTryOf(t, path)
	var held sync.Mutex
	calls := map[string]int{}
	full := http.NewServeMux()
	full.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		held.Lock()
		calls[strings.TrimPrefix(r.URL.Path, "/api/v2/issues/")]++
		held.Unlock()
		core.WriteJSON(out, apicode.EditQueueFull.Status(), core.ErrorBodyForTest{Code: apicode.EditQueueFull.Name(), Error: "the edit queue is full"})
	})
	(*api.ServerGoingWritesForTest(w.Server)) = full
	w.PlannerCarriesOut(t, 2*time.Second)
	plan := w.ReadPlan(t, path)
	for i, key := range keys {
		if row := plan.Rows[i]; row.State != "failed" || row.Reason != "the edit queue is full" {
			t.Fatalf("change %d is %s %q, want failed with the queue's refusal", i+1, row.State, row.Reason)
		}
		if calls[key] < 3 {
			t.Errorf("change %d was called %d times on the run's last try, want three tries at least: its retries and then its final call", i+1, calls[key])
		}
	}
}

func TestARunThatEndsWithApprovedChangesUnmadeSaysWhichWereNotMade(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	path := w.ApproveAll(t, "close both", testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work"))
	before := w.Issues(t)
	w.LastTryOf(t, path)
	w.LapseMembershipInWrites(t, 1000)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	w.Unchanged(t, before)
	var state, reason string
	if err := w.Db.Pool.QueryRow(ctx, `select state, coalesce(stop_reason, '') from going_runs where id = $1::uuid`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if want := "CALL_FAILED: approved changes 1 and 2 were not made"; state != "failed" || reason != want {
		t.Fatalf("the run is %s %q, want failed %q: change 2 was never tried", state, reason, want)
	}
}

func TestTheLastTryOfAChangeThatMeetsAServerFaultKeepsItsLastNamedRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		first  core.ErrorBodyForTest
		told   string
	}{
		{"after a named refusal", apicode.EditQueueFull.Status(), core.ErrorBodyForTest{Code: apicode.EditQueueFull.Name(), Error: "the edit queue is full"}, "the edit queue is full"},
		{"after server faults alone", http.StatusInternalServerError, core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "internal server error"}, core.GoingRowUnwrittenWordsForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			path := w.ApproveClose(t, issue)
			before := w.Issues(t)
			w.LastTryOf(t, path)
			writes := 0
			faulty := http.NewServeMux()
			faulty.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				writes++
				if writes == 1 {
					core.WriteJSON(out, tc.status, tc.first)
					return
				}
				core.WriteJSON(out, http.StatusInternalServerError, core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "internal server error"})
			})
			(*api.ServerGoingWritesForTest(w.Server)) = faulty
			w.PlannerCarriesOut(t, lastTryAtOnce)
			if row := w.ReadPlan(t, path).Rows[0]; row.State != "failed" || row.Reason != tc.told || writes != 2 {
				t.Fatalf("after %d writes the change is %s %q, want failed %q after two", writes, row.State, row.Reason, tc.told)
			}
			w.Unchanged(t, before)
		})
	}
}

func TestAChangeWhoseWriteCommitsAfterItsLastTryWasAnsweredIsDone(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	path := w.ApproveClose(t, issue)
	w.LastTryOf(t, path)
	apitest.SeedExec(t, w.Db, "make a landing's commit wait", `create function hold_landing() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock_shared(4242);
			return null;
		end $$`)
	apitest.SeedExec(t, w.Db, "hold each landing at its commit", `create constraint trigger hold_landing after insert on going_plan_landings
		deferrable initially deferred for each row execute function hold_landing()`)
	gate, err := w.Db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.WithoutCancel(ctx))
	var gatePID int
	if err := gate.QueryRow(ctx, `select pg_backend_pid() from (select pg_advisory_xact_lock(4242)) held`).Scan(&gatePID); err != nil {
		t.Fatal(err)
	}
	queued := func() int {
		var count int
		if err := w.Db.Pool.QueryRow(ctx, `with recursive waiting(pid) as (
				select pid from pg_locks where not granted and $1 = any(pg_blocking_pids(pid))
				union
				select blocked.pid from pg_locks blocked, waiting
				where not blocked.granted and waiting.pid = any(pg_blocking_pids(blocked.pid))
			) select count(*) from waiting`, gatePID).Scan(&count); err != nil {
			return -1
		}
		return count
	}
	routes, writes := (*api.ServerGoingWritesForTest(w.Server)), 0
	lost := http.NewServeMux()
	lost.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		writes++
		if writes == 2 {
			go routes.ServeHTTP(httptest.NewRecorder(), r.WithContext(context.WithoutCancel(r.Context())))
			testwait.Until(t, "the last try's write to wait at its commit", func() (int, bool) { n := queued(); return n, n >= 1 })
		}
		core.WriteJSON(out, http.StatusInternalServerError, core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "internal server error"})
	})
	(*api.ServerGoingWritesForTest(w.Server)) = lost
	released := make(chan struct{})
	go func() {
		defer close(released)
		for queued() < 2 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
		_ = gate.Rollback(context.WithoutCancel(ctx))
	}()
	w.PlannerCarriesOut(t, lastTryAtOnce)
	testwait.Receive(t, "the commit to be let through", released)
	w.RequireClosedOnce(t, path, issue)
}

func TestALastTryWhoseIssuesStayLockedFailsEachOfTheirChangesWithItsReasonAndCarriesOutTheNext(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	keys := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work"), w.FileIssue(t, "Pier work"), w.FileIssue(t, "Quay work")}
	busy, free := keys[:3], keys[3]
	path := w.ApproveAll(t, "close the four", keys...)
	w.LastTryOf(t, path)
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, w.Db), busy...)
	planner, run := w.PlannerClaims(t, time.Minute)
	planner.LastClaimTime = 12 * time.Second
	started := time.Now()
	planner.Work(ctx, run)
	took := time.Since(started)
	waiting, err := storetest.LockWaiters(ctx, hold.Tx)
	if err != nil {
		t.Fatal(err)
	}
	hold.Release()
	rows := w.Reaches(t, path, "done").Plan.Rows
	for i, row := range rows {
		want := "failed"
		if keys[i] == free {
			want = "done"
		}
		if row.State != want || (want == "failed") != (row.Reason == core.GoingRowUnwrittenWordsForTest) {
			t.Errorf("after the last try of %s change %d is %s %q, want %s", took, i+1, row.State, row.Reason, want)
		}
	}
	if waiting != 0 {
		t.Errorf("%d writes still wait on %v after their changes were stored as failed", waiting, busy)
	}
	var busyEvents, freeClosed int
	if err := w.Db.Pool.QueryRow(ctx, `select
		count(*) filter (where issue_key = any($2::text[])), count(*) filter (where issue_key = $3 and type = 'issue.closed')
		from events where actor->'act'->>'run' = $1`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), busy, free).Scan(&busyEvents, &freeClosed); err != nil {
		t.Fatal(err)
	}
	if busyEvents != 0 || freeClosed != 1 {
		t.Errorf("the run wrote %d events on %v and closed %s %d times, want none and once", busyEvents, busy, free, freeClosed)
	}
}

func TestALastTryGivesTheChangeAfterARefusedOneItsCallThoughEarlierChangesTookTime(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	keys := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work"), w.FileIssue(t, "Pier work"), w.FileIssue(t, "Quay work")}
	path := w.ApproveAll(t, "close the four", keys...)
	w.LastTryOf(t, path)
	routes := *api.ServerGoingWritesForTest(w.Server)
	var held sync.Mutex
	calls := map[string]int{}
	later := http.NewServeMux()
	later.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.URL.Path, "/api/v2/issues/")
		held.Lock()
		calls[key]++
		refused := key == keys[2] || (calls[key] <= 2 && key != keys[3])
		held.Unlock()
		if refused {
			core.WriteJSON(out, apicode.EditQueueFull.Status(), core.ErrorBodyForTest{Code: apicode.EditQueueFull.Name(), Error: "the edit queue is full"})
			return
		}
		routes.ServeHTTP(out, r)
	})
	*api.ServerGoingWritesForTest(w.Server) = later
	planner, run := w.PlannerClaims(t, time.Minute)
	planner.LastClaimTime = 30 * time.Second
	planner.Work(t.Context(), run)
	rows := w.Reaches(t, path, "done").Plan.Rows
	held.Lock()
	defer held.Unlock()
	for i, want := range []struct{ state, reason string }{{"done", ""}, {"done", ""}, {"failed", "the edit queue is full"}, {"done", ""}} {
		if rows[i].State != want.state || rows[i].Reason != want.reason {
			t.Fatalf("change %d is %s %q after %d calls, want %s %q; calls %v", i+1, rows[i].State, rows[i].Reason, calls[keys[i]], want.state, want.reason, calls)
		}
	}
	if calls[keys[0]] != 3 || calls[keys[1]] != 3 || calls[keys[3]] != 1 {
		t.Fatalf("the changes were called %v, want changes 1 and 2 three times and change 4 once", calls)
	}
}

func TestALastTryWithMoreChangesThanItsTimeAllowsStoresEachAsFailedWithItsReason(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	keys := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")}
	for i := range 9 {
		keys = append(keys, w.FileIssue(t, fmt.Sprintf("Harbour work %d", i+1)))
	}
	path := w.ApproveAll(t, "close the ten", keys...)
	before := w.Issues(t)
	w.LastTryOf(t, path)
	slow := http.NewServeMux()
	slow.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
		core.WriteJSON(out, http.StatusInternalServerError, core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "internal server error"})
	})
	*api.ServerGoingWritesForTest(w.Server) = slow
	planner, run := w.PlannerClaims(t, time.Minute)
	planner.LastClaimTime = 2 * time.Second
	planner.Work(t.Context(), run)
	rows := w.Reaches(t, path, "done").Plan.Rows
	tried := true
	for i, row := range rows {
		if i > 0 && row.Reason == core.GoingRowUntriedWordsForTest {
			tried = false
		}
		want := core.GoingRowUnwrittenWordsForTest
		if !tried {
			want = core.GoingRowUntriedWordsForTest
		}
		if row.State != "failed" || row.Reason != want {
			t.Errorf("change %d of %d is %s %q; want failed %q: each change the last try reached in time fails unwritten, as its write needs more than its share, and each change after its time ran out fails untried",
				i+1, len(rows), row.State, row.Reason, want)
		}
	}
	w.Unchanged(t, before)
}

func TestAChangeTheLastTryReachesAfterItsTimeRanOutIsStoredUntriedAndNotWritten(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	keys := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work")}
	path := w.ApproveAll(t, "close the two", keys...)
	before := w.Issues(t)
	w.LastTryOf(t, path)
	var writes sync.Mutex
	written := 0
	counted := http.NewServeMux()
	counted.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		writes.Lock()
		written++
		writes.Unlock()
		core.WriteJSON(out, http.StatusInternalServerError, core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "internal server error"})
	})
	*api.ServerGoingWritesForTest(w.Server) = counted
	planner, run := w.PlannerClaims(t, time.Minute)
	planner.LastClaimTime = time.Nanosecond
	planner.Work(t.Context(), run)
	for i, row := range w.Reaches(t, path, "done").Plan.Rows {
		if row.State != "failed" || row.Reason != core.GoingRowUntriedWordsForTest {
			t.Errorf("change %d, which the last try reached after its time ran out, is %s %q; want failed %q", i+1, row.State, row.Reason, core.GoingRowUntriedWordsForTest)
		}
	}
	writes.Lock()
	defer writes.Unlock()
	if written != 0 {
		t.Errorf("the server tried %d writes of changes that the last try reached after its time ran out, want none", written)
	}
	w.Unchanged(t, before)
}

func TestOnlyALastTryLeavesAnApprovedChangeUntried(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	path := w.ApproveClose(t, issue)
	before := w.Issues(t)
	_, listener, run := w.PlannerClaimsOn(t, time.Minute)
	request := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindRoute,
		Row: &run.Rows[0].PlanRow, Tool: run.Rows[0].Tool, Arguments: run.Rows[0].Arguments, Last: true, Untried: true}
	if _, refusal := core.AgentListenerCallForTest(listener, t.Context(), request); refusal == nil || refusal.Code != agentwire.CodeCallRefused {
		t.Fatalf("an untried call on a claim before the last = %v, want CALL_REFUSED", refusal)
	}
	w.RequireStillApproved(t, path, before, "an untried call on a claim before the last")
}

func TestTheFinalWriteOfALastTryEndsInTimeToKeepItsOwnRefusal(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	path := w.ApproveClose(t, issue)
	before := w.Issues(t)
	w.LastTryOf(t, path)
	var writes sync.Mutex
	calls := 0
	busy := http.NewServeMux()
	busy.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		writes.Lock()
		calls++
		final := calls > 1
		writes.Unlock()
		<-r.Context().Done()
		if !final {
			core.WriteJSON(out, http.StatusInternalServerError, core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "internal server error"})
			return
		}
		core.WriteJSON(out, apicode.EditQueueFull.Status(), core.ErrorBodyForTest{Code: apicode.EditQueueFull.Name(), Error: "the issue stayed busy until the write's time ended"})
	})
	*api.ServerGoingWritesForTest(w.Server) = busy
	planner, run := w.PlannerClaims(t, time.Minute)
	planner.LastClaimTime = 6 * time.Second
	planner.Work(t.Context(), run)
	if row := w.Reaches(t, path, "done").Plan.Rows[0]; row.State != "failed" || row.Reason != "the issue stayed busy until the write's time ended" {
		t.Fatalf("a final write answered only as its time ended left the change %s %q, want failed with that answer's refusal", row.State, row.Reason)
	}
	w.Unchanged(t, before)
}

func TestAFinalCallThatEndsOnItsOwnLimitWithinItsShareStoresTheChangeAsFailed(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	path := w.ApproveClose(t, issue)
	before := w.Issues(t)
	w.LastTryOf(t, path)
	planner, listener, run := w.PlannerClaimsOn(t, time.Nanosecond)
	callTime := 2 * time.Second
	*core.AgentListenerCallTimeForTest(listener) = callTime
	gate, err := w.Db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.WithoutCancel(ctx))
	if _, err := gate.Exec(ctx, `set local idle_in_transaction_session_timeout = '60s'`); err != nil {
		t.Fatal(err)
	}
	if err := core.LockGoingWrites(ctx, gate, run.ID); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	planner.Work(ctx, run)
	took := time.Since(started)
	var held bool
	if err := gate.QueryRow(ctx, `select exists(select from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted)`).Scan(&held); err != nil || !held {
		t.Fatalf("the hold of the run's writes ended while the planner ran: held=%t (%v)", held, err)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if took > 15*callTime {
		t.Fatalf("the last try took %s, want its calls to end on their own limit of %s, long before the change's share", took, callTime)
	}
	if row := w.Reaches(t, path, "done").Plan.Rows[0]; row.State != "failed" || row.Reason != core.GoingRowUnwrittenWordsForTest {
		t.Fatalf("a final call that ended on its own limit within its share left the change %s %q, want failed %q", row.State, row.Reason, core.GoingRowUnwrittenWordsForTest)
	}
	w.Unchanged(t, before)
}
