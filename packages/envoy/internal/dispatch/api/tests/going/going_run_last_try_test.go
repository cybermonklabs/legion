//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheLastTryGivesEachChangeItsRetriesAndItsFinalCall(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	keys := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work"), w.FileIssue(t, "Pier work")}
	path := w.ApproveAll(t, "close the three", keys...)
	var held sync.Mutex
	calls := map[string]int{}
	full := http.NewServeMux()
	full.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		held.Lock()
		calls[strings.TrimPrefix(r.URL.Path, "/api/v2/issues/")]++
		held.Unlock()
		core.WriteErrorForTest(out, r, apicode.EditQueueFull, "the edit queue is full")
	})
	testserver.GoingWritesOf(w.Server).Put(full)
	w.PlannerCarriesOut(t, 0)
	plan := w.ReadPlan(t, path)
	for i, key := range keys {
		if row := plan.Rows[i]; row.State != "failed" || row.Reason != "the edit queue is full" {
			t.Fatalf("change %d is %s %q, want failed with the queue's refusal", i+1, row.State, row.Reason)
		}
		if calls[key] != agentwire.RowTries {
			t.Errorf("change %d was called %d times, want three tries in all: its retries and then its final call", i+1, calls[key])
		}
	}
}

func TestARunThatEndsWithApprovedChangesUnmadeSaysWhichWereNotMade(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	path := w.ApproveAll(t, "close both", testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work"))
	before := w.Issues(t)
	w.LapseMembershipInWrites(t, 1000)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	w.Unchanged(t, before)
	var state, reason string
	if err := w.Db.Pool.QueryRow(ctx, `select state, coalesce(stop_reason, '') from going_runs where id = $1::uuid`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&state, &reason); err != nil {
		t.Fatal(err)
	}
	if want := "CALL_FAILED: the agent could not finish this run"; state != "failed" || reason != want {
		t.Fatalf("the run is %s %q, want failed %q", state, reason, want)
	}
	var tries []int32
	if err := w.Db.Pool.QueryRow(ctx, `select array_agg(tries order by row) from going_plan_rows where run_id = $1::uuid`,
		strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&tries); err != nil {
		t.Fatal(err)
	}
	if rows := w.StoredRowStates(t, path); !slices.Equal(rows, []string{"approved", "approved"}) || !slices.Equal(tries, []int32{agentwire.RowTries, 0}) {
		t.Fatalf("the changes are %v after %v tries, want both approved, so the plan says neither was made, after three tries of change 1 and none of change 2", rows, tries)
	}
}

func TestTheLastTryOfAChangeThatMeetsAServerFaultKeepsItsLastNamedRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		code  apicode.Code
		words string
		told  string
	}{
		{"after a named refusal", apicode.EditQueueFull, "the edit queue is full", "the edit queue is full"},
		{"after server faults alone", apicode.InternalError, "internal server error", going.GoingRowUnwrittenWordsForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			path := w.ApproveClose(t, issue)
			before := w.Issues(t)
			writes := 0
			faulty := http.NewServeMux()
			faulty.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				writes++
				if writes == 1 {
					core.WriteErrorForTest(out, r, tc.code, tc.words)
					return
				}
				core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
			})
			testserver.GoingWritesOf(w.Server).Put(faulty)
			w.PlannerCarriesOut(t, lastTryAtOnce)
			if row := w.ReadPlan(t, path).Rows[0]; row.State != "failed" || row.Reason != tc.told || writes != agentwire.RowTries {
				t.Fatalf("after %d writes the change is %s %q, want failed %q after three", writes, row.State, row.Reason, tc.told)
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
	routes, writes := testserver.GoingWritesOf(w.Server).Handler(), 0
	lost := http.NewServeMux()
	lost.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		writes++
		if writes == agentwire.RowTries-1 {
			go routes.ServeHTTP(httptest.NewRecorder(), r.WithContext(context.WithoutCancel(r.Context())))
			testwait.Until(t, "the last try's write to wait at its commit", func() (int, bool) { n := queued(); return n, n >= 1 })
		}
		core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
	})
	testserver.GoingWritesOf(w.Server).Put(lost)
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
