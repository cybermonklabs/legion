//go:build testhooks

package going_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	keys := []string{testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Harbour work")}
	path := w.ApproveAll(t, "close both", keys...)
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
	plan := w.ReadPlan(t, path)
	if rows := []string{plan.Rows[0].State, plan.Rows[1].State}; !slices.Equal(rows, []string{"failed", "approved"}) || plan.Rows[0].Reason != going.GoingRowSignInWordsForTest || !slices.Equal(tries, []int32{agentwire.RowTries, 0}) {
		t.Fatalf("the changes are %v (change 1 %q) after %v tries, want change 1 failed %q after its three tries, and change 2 approved and not tried, so the plan says it was not made",
			rows, plan.Rows[0].Reason, tries, going.GoingRowSignInWordsForTest)
	}
	apitest.SeedExec(t, w.Db, "let the sign-in be confirmed again", `drop trigger lapse_confirmation on issues`)
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, going.GoingRunInputForTest{Words: "close both", Continues: apitest.RunIDOf(path)}, "")
	apitest.RequireCommandStatus(t, "Continue", res, http.StatusCreated)
	next := apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, res).ID
	w.PlannerCarriesOut(t, time.Hour)
	w.Unchanged(t, before)
	carried := w.ReadPlan(t, next)
	if carried.State != "waiting" || len(carried.Rows) != 1 {
		t.Fatalf("the Continue's plan is %s with %d rows, want change 2 alone, waiting for its person", carried.State, len(carried.Rows))
	}
	apitest.RequireCommandStatus(t, "approve the carried change", w.Review(t, next, carried, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	w.RequireClosedOnce(t, next, keys[1])
	if first := before[slices.IndexFunc(before, func(issue apitest.CommandIssue) bool { return issue.Key == keys[0] })]; !slices.Contains(w.Issues(t), first) {
		t.Fatalf("the Continue changed %s, whose change failed and is not carried", keys[0])
	}
}

// A change that moved after two refused tries waits for its person again, and a change the person
// approves again is a new approved change, with three tries of its own.
func TestAChangeItsPersonApprovesAgainAfterItMovedHasThreeTriesOfItsOwn(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	path := w.ApproveClose(t, issue)
	routes, writes, refusing := testserver.GoingWritesOf(w.Server).Handler(), new(atomic.Int32), http.NewServeMux()
	refusing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		switch writes.Add(1) {
		case 1, 2, 4, 5:
			core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
			return
		case 3:
			if res := apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"title": "Ferry work moved"}, ""); res.Code != http.StatusOK {
				t.Errorf("rename %s while its close is sent: %d %s", issue, res.Code, res.Body)
			}
		}
		routes.ServeHTTP(out, r)
	})
	testserver.GoingWritesOf(w.Server).Put(refusing)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	moved := w.ReadPlan(t, path)
	if moved.State != "waiting" || moved.Rows[0].State != "waiting" || writes.Load() != 3 {
		t.Fatalf("after two refused tries and a third that met the rename, the plan is %s with the change %s after %d writes, want both waiting after 3",
			moved.State, moved.Rows[0].State, writes.Load())
	}
	apitest.RequireCommandStatus(t, "approve the moved close again", w.Review(t, path, moved, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	if row := w.ReadPlan(t, path).Rows[0]; row.State != "done" || writes.Load() != 6 {
		t.Fatalf("after its person approved the moved close again the change is %s %q after %d writes, want done after three more tries (6 writes)",
			row.State, row.Reason, writes.Load())
	}
	w.RequireClosedOnce(t, path, issue)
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

// A change that had its three tries and is approved still, as a crash in its last send leaves it,
// is not sent again: the claim that finds it settles it by its request key. A send under the key
// that committed makes it done, in the words of an answer lost; a key still running leaves it
// possibly made; and no key leaves it failed.
func TestAClaimOfAChangeThatHadItsThreeTriesSendsNothingAndSettlesItByItsRequestKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key, state, told string
	}{
		{"key_committed", "committed", "done", going.GoingAnswerLostWordsForTest},
		{"key_running", "running", "unknown", going.GoingRowUnknownWordsForTest},
		{"no_key", "", "failed", going.GoingRowUnwrittenWordsForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := startCommandCall(t, "The ferry waits for the tide.")
			routes, later, crashing := testserver.GoingWritesOf(c.W.Server).Handler(), new(atomic.Int32), http.NewServeMux()
			var crashed atomic.Bool
			crashing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				if crashed.Load() {
					later.Add(1)
					routes.ServeHTTP(out, r)
					return
				}
				if tc.key != "" {
					routes.ServeHTTP(httptest.NewRecorder(), r)
				}
				core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
			})
			testserver.GoingWritesOf(c.W.Server).Put(crashing)
			row := c.Run.Rows[0]
			_, err := c.Client.Call(t.Context(), agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken, Step: c.Step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			t.Logf("the send before the crash answered %v", err)
			if tc.key == "running" {
				apitest.SeedExec(t, c.W.Db, "leave the key as a send that still runs leaves it", `update request_keys
					set status = null, headers = null, response = null, committed_at = null, recovery = null, leased_at = now()
					where starts_with(idempotency_key, 'going.' || $1 || '.')`, c.Id)
			}
			apitest.SeedExec(t, c.W.Db, "count the three tries that a crash in the last send leaves", `update going_plan_rows set tries = $2 where run_id = $1::uuid`, c.Id, agentwire.RowTries)
			crashed.Store(true)
			c.W.ExpireLease(t, c.Id)
			c.W.PlannerCarriesOut(t, lastTryAtOnce)
			if got := c.W.ReadPlan(t, c.Path).Rows[0]; later.Load() != 0 || got.State != tc.state || got.Reason != tc.told {
				t.Fatalf("the claim of a change after its three tries sent it %d more times and reads it %s %q; want no send and the change %s %q",
					later.Load(), got.State, got.Reason, tc.state, tc.told)
			}
		})
	}
}

// A try of a change that the server cannot count is not sent: the agent is told to try again, so a
// change is never sent beyond its count.
func TestATryOfAChangeThatTheServerCannotCountIsNotSent(t *testing.T) {
	t.Parallel()
	const words = "The ferry is counted."
	w := testserver.NewCommandWitness(t)
	fault := &apitest.RestingFault{FailingStatement: apitest.FailingStatement{Marker: "set tries = tries + 1"}, Once: true}
	api.ServerDepsForTest(w.Server).Store = storetest.TracedStore(t, w.Db, fault)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	path, client := w.Propose(t, "Comment on the issue", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": words}))
	apitest.RequireCommandStatus(t, "approve the comment", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0})
	fault.Armed.Store(true)
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	var refusal *agentwire.Error
	if made := (testserver.CommandCallRun{W: w, Issue: issue}).Comments(t, words); !errors.As(err, &refusal) || refusal.Code != apicode.AgentCallFailed.FrameName() || fault.Failed.Load() != 1 || made != 0 {
		t.Fatalf("a try whose count failed %d times answered %d %s, %v, and made %d comments; want %s and no comment",
			fault.Failed.Load(), answer.Status, answer.Body, err, made, apicode.AgentCallFailed.FrameName())
	}
}

func TestAnApprovedChangeGoesOnWhenNoAgentHeldItsRunForMoreThanThreeMinutes(t *testing.T) {
	t.Parallel()
	const words = "The ferry waits for its crew."
	c := startCommandCall(t, words)
	if _, err := c.W.Db.Pool.Exec(t.Context(), `update going_runs set lease_ends_at = now() - interval '3 minutes 1 second' where id = $1::uuid`, c.Id); err != nil {
		t.Fatal(err)
	}
	if err := goingrun.Recover(t.Context(), api.ServerDepsForTest(c.W.Server).Store.Pool); err != nil {
		t.Fatal(err)
	}
	res := apitest.DispatchRequest(t, c.W.Alice, http.MethodGet, c.Path, nil, "")
	apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
	if run := apitest.DecodeBody[struct {
		State      string `json:"state"`
		StopReason string `json:"stop_reason"`
	}](t, res); run.State != "queued" {
		t.Fatalf("no agent held the run for 3m1s, and it reads %s %q; want it queued for the next agent", run.State, run.StopReason)
	}
	c.W.PlannerCarriesOut(t, lastTryAtOnce)
	if row, made := c.W.ReadPlan(t, c.Path).Rows[0], c.Comments(t, words); row.State != "done" || made != 1 {
		t.Fatalf("the next agent left the approved change %s %q with %d comments made; want it done, made once", row.State, row.Reason, made)
	}
}
