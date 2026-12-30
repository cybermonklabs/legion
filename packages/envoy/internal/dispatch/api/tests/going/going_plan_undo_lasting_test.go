//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/testwait"
)

func undoLineOf(t *testing.T, undone goingplan.Undo, row int) goingplan.UndoLine {
	t.Helper()
	at := slices.IndexFunc(undone.Lines, func(line goingplan.UndoLine) bool { return line.Row == row })
	if at < 0 {
		t.Fatalf("the undo has no line for change %d: %+v", row+1, undone)
	}
	return undone.Lines[at]
}

func requireUndoField(t *testing.T, line goingplan.UndoLine, field string, ok bool, message string) {
	t.Helper()
	if len(line.Fields) != 1 || line.Fields[0].Field != field || line.Fields[0].OK != ok || line.Fields[0].Message != message {
		t.Fatalf("change %d undid %+v, want %s ok=%t %q", line.Row+1, line.Fields, field, ok, message)
	}
}

func TestUndoKeepsAChangeWhoseReversalIsRefusedForGoodAndUndoesTheOlderOnes(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	blocked := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	blocker, renamed := w.FileIssue(t, "Harbour work"), w.FileIssue(t, "Pier work")
	apitest.RequireCommandStatus(t, "make the ferry work wait on the harbour work", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+blocked, map[string]any{"needs_add": []string{blocker}}, ""), http.StatusOK)
	path := w.CarryOutAll(t, "rename the pier work and let the ferry work stop waiting",
		apitest.E4Rename(t, renamed, "Renamed pier work"),
		agentwire.PlanChange{Tool: "dispatch_issue_blocker_remove", Arguments: apitest.CommandJSON(t, map[string]any{"issue": blocked, "blocked_by": []string{blocker}})})
	apitest.RequireCommandStatus(t, "Bob makes the harbour work wait on the ferry work", apitest.DispatchRequest(t, w.Bob, http.MethodPatch,
		"/api/v2/issues/"+blocker, map[string]any{"needs_add": []string{blocked}}, ""), http.StatusOK)

	const cycle = "kept; putting the blocker back would make issues wait on each other in a loop"
	for _, press := range []string{"first", "second"} {
		undone := w.Undo(t, path, http.StatusOK)
		requireUndoField(t, undoLineOf(t, undone, 1), "blocked_by", false, cycle)
		requireUndoField(t, undoLineOf(t, undone, 0), "title", true, "reversed")
		apitest.E4IssueTitle(t, w.Alice, renamed, "", "Pier work")
		var waits bool
		if err := w.Db.Pool.QueryRow(t.Context(), `select exists (select from issue_links
			where issue_key = $1 and target_key = $2 and kind = 'blocked_by')`, blocked, blocker).Scan(&waits); err != nil || waits {
			t.Fatalf("after the %s Undo the ferry work waits on the harbour work again (%v)", press, err)
		}
	}
}

func TestUndoKeepsAStatusThatOnlyTheIssuesArchitectMayPutBack(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work")
	renamed := w.FileIssue(t, "Pier work")
	apitest.RequireCommandStatus(t, "move the ferry work to testing", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]any{"status": "testing"}, ""), http.StatusOK)
	apitest.RequireCommandStatus(t, "give the ferry work to Legion", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]any{"labels_add": []string{"legion"}}, ""), http.StatusOK)
	path := w.CarryOutAll(t, "rename the pier work and move the ferry work back to todo",
		apitest.E4Rename(t, renamed, "Renamed pier work"),
		agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]any{"issue": issue, "status": "todo"})})

	words := "kept; Dispatch refused to reverse it: " + issue + " stays todo: only the issue architect's proven session can move it to testing."
	for range 2 {
		undone := w.Undo(t, path, http.StatusOK)
		requireUndoField(t, undoLineOf(t, undone, 1), "status", false, words)
		requireUndoField(t, undoLineOf(t, undone, 0), "title", true, "reversed")
		apitest.E4IssueTitle(t, w.Alice, renamed, "", "Pier work")
	}
}

func TestUndoTriesAgainAReversalWhoseRefusalPassesByItselfAndKeepsOneThatLasts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		code   apicode.Code
		status int
	}{
		{"a contended rank", apicode.RankContended, http.StatusInternalServerError},
		{"a contended parent", apicode.ParentContended, http.StatusInternalServerError},
		{"an ended sign-in", apicode.NoIdentity, http.StatusConflict},
		{"a plan that changed", apicode.GoingPlanChanged, http.StatusConflict},
		{"a run that has not ended", apicode.GoingRunNotEnded, http.StatusConflict},
		{"a fault of the server", apicode.InternalError, http.StatusInternalServerError},
		{"a refusal that lasts", apicode.ParentStatusConflict, http.StatusOK},
	} {
		t.Run(strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			path := w.CarryOutAll(t, "rename the ferry work", apitest.E4Rename(t, issue, "Renamed ferry work"))
			routes := (*api.ServerGoingWritesForTest(w.Server))
			w.AnswerWritesTo(issue, tc.code.Status(), core.ErrorBodyForTest{Code: tc.code.Name(), Error: "the write was refused"})
			if tc.status == http.StatusOK {
				for _, key := range []string{"first-undo", "second-undo"} {
					requireUndoField(t, undoLineOf(t, w.UndoKeyed(t, path, key, http.StatusOK), 0), "title", false,
						"kept; Dispatch refused to reverse it: the write was refused")
					(*api.ServerGoingWritesForTest(w.Server)) = routes
					apitest.E4IssueTitle(t, w.Alice, issue, "", "Renamed ferry work")
				}
				return
			}
			w.UndoKeyed(t, path, "first-undo", tc.status)
			apitest.E4IssueTitle(t, w.Alice, issue, "", "Renamed ferry work")
			(*api.ServerGoingWritesForTest(w.Server)) = routes
			again := "first-undo"
			if tc.status == http.StatusConflict {
				again = "second-undo"
			}
			requireUndoField(t, undoLineOf(t, w.UndoKeyed(t, path, again, http.StatusOK), 0), "title", true, "reversed")
			apitest.E4IssueTitle(t, w.Alice, issue, "", "Original ferry work")
		})
	}
}

func TestAnUndoWhoseSignInEndsKeepsNoChangeAndRunsAgainAfterASignIn(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name    string
		lasting bool
	}{
		{"before_the_write", false},
		{"after_a_lasting_refusal", true},
	} {
		for _, end := range []struct{ name, change string }{
			{"signed_out", `update user_sessions set generation = generation + 1 where login = $1`},
			{"member_removed", `update people set refresh_token = null, confirmed_at = null where email = $1`},
			{"sign_in_provider_down", `update people set confirmed_at = now() - interval '2 hours' where email = $1`},
		} {
			t.Run(order.name+"/"+end.name, func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				older := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original harbour work")
				newer := w.FileIssue(t, "Original ferry work")
				path := w.CarryOutAll(t, "rename the harbour work and the ferry work",
					apitest.E4Rename(t, older, "Renamed harbour work"), apitest.E4Rename(t, newer, "Renamed ferry work"))
				routes, ending := (*api.ServerGoingWritesForTest(w.Server)), http.NewServeMux()
				ending.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/api/v2/issues/"+newer {
						routes.ServeHTTP(out, r)
						return
					}
					if tag, err := w.Db.Pool.Exec(t.Context(), end.change, apitest.CommandWitnessAlice); err != nil || tag.RowsAffected() != 1 {
						t.Errorf("end alice's sign-in: %s (%v)", tag, err)
					}
					if order.lasting {
						core.WriteJSON(out, apicode.ParentStatusConflict.Status(), core.ErrorBodyForTest{Code: apicode.ParentStatusConflict.Name(), Error: "the write was refused"})
						return
					}
					routes.ServeHTTP(out, r)
				})
				(*api.ServerGoingWritesForTest(w.Server)) = ending

				res := apitest.ReverseCommand(w.Alice, path)
				if code, told := testserver.RefusalOf(t, res); res.Code != http.StatusConflict || code != apicode.GoingPlanChanged.Name() || told != "your sign-in ended" {
					t.Errorf("the Undo whose sign-in ended answers HTTP %d %s, want 409 %s that says the sign-in ended", res.Code, res.Body, apicode.GoingPlanChanged.Name())
				}
				var kept []int32
				if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(array_agg(l.row order by l.row), '{}') from going_plan_landings l
					where l.run_id = $1::uuid and l.reversal is not null`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/")).Scan(&kept); err != nil || len(kept) != 0 {
					t.Errorf("the Undo whose sign-in ended stored the reversal of changes %v (%v), want none", kept, err)
				}

				(*api.ServerGoingWritesForTest(w.Server)) = routes
				again := testserver.NewCookieCommandWitness(t, w.Db, false)
				undone := again.Undo(t, path, http.StatusOK)
				requireUndoField(t, undoLineOf(t, undone, 1), "title", true, "reversed")
				requireUndoField(t, undoLineOf(t, undone, 0), "title", true, "reversed")
				apitest.E4IssueTitle(t, again.Alice, newer, "", "Original ferry work")
				apitest.E4IssueTitle(t, again.Alice, older, "", "Original harbour work")
			})
		}
	}
}

func TestAnUndoWhoseSignInEndsWhileItStoresALastingRefusalKeepsNoChange(t *testing.T) {
	t.Parallel()
	for _, signIn := range []struct {
		name  string
		ended bool
	}{
		{"signed_out_while_the_store_waits", true},
		{"signed_in_throughout", false},
	} {
		t.Run(signIn.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			path := w.CarryOutAll(t, "rename the ferry work", apitest.E4Rename(t, issue, "Renamed ferry work"))
			run := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
			reversals := func() int {
				t.Helper()
				var n int
				if err := w.Db.Pool.QueryRow(ctx, `select count(*) from going_plan_landings where run_id = $1::uuid and reversal is not null`, run).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			routes := *api.ServerGoingWritesForTest(w.Server)
			w.AnswerWritesTo(issue, apicode.ParentStatusConflict.Status(), core.ErrorBodyForTest{Code: apicode.ParentStatusConflict.Name(), Error: "the write was refused"})
			apitest.SeedExec(t, w.Db, "a store of a reversal that waits for a lock",
				`create function hold_reversal() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(927418); return new; end $$`)
			apitest.SeedExec(t, w.Db, "each store of a reversal waits for that lock",
				`create trigger hold_reversal before update of reversal on going_plan_landings for each row when (new.reversal is not null) execute function hold_reversal()`)
			gate, err := w.Db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback(context.WithoutCancel(ctx))
			var holder int
			if err := gate.QueryRow(ctx, `select pg_backend_pid() from (select pg_advisory_xact_lock(927418)) held`).Scan(&holder); err != nil {
				t.Fatal(err)
			}
			var res *httptest.ResponseRecorder
			answered := make(chan struct{})
			go func() {
				defer close(answered)
				res = apitest.ReverseCommand(w.Alice, path)
			}()
			testwait.Until(t, "the Undo's store of the refusal to wait for the lock", func() (int, bool) {
				var n int
				err := w.Db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
					where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, holder).Scan(&n)
				return n, err == nil && n > 0
			})
			if signIn.ended {
				signOut, stop := context.WithTimeout(ctx, 2*time.Second)
				defer stop()
				if tag, err := w.Db.Pool.Exec(signOut, `update user_sessions set generation = generation + 1 where login = $1`, apitest.CommandWitnessAlice); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("alice signs out while the Undo's store waits: %s (%v)", tag, err)
				}
			}
			if n := reversals(); n != 0 {
				t.Fatalf("the run holds %d reversals while the Undo's store waits, want none", n)
			}
			if err := gate.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the Undo to answer", answered)
			if !signIn.ended {
				if n := reversals(); res.Code != http.StatusOK || n != 1 {
					t.Fatalf("the Undo of a person signed in throughout answers HTTP %d %s and keeps %d reversals, want 200 and 1", res.Code, res.Body, n)
				}
				return
			}
			if code, told := testserver.RefusalOf(t, res); res.Code != http.StatusConflict || code != apicode.GoingPlanChanged.Name() || told != "your sign-in ended" {
				t.Errorf("the Undo whose sign-in ended while it stored answers HTTP %d %s, want 409 %s that says the sign-in ended", res.Code, res.Body, apicode.GoingPlanChanged.Name())
			}
			if n := reversals(); n != 0 {
				t.Errorf("the Undo whose sign-in ended while it stored keeps %d reversals, want none", n)
			}
			*api.ServerGoingWritesForTest(w.Server) = routes
			again := testserver.NewCookieCommandWitness(t, w.Db, false)
			requireUndoField(t, undoLineOf(t, again.Undo(t, path, http.StatusOK), 0), "title", true, "reversed")
			apitest.E4IssueTitle(t, again.Alice, issue, "", "Original ferry work")
		})
	}
}
