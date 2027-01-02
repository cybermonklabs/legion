//go:build testhooks

package going_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func e4Claim(t *testing.T, issue string) agentwire.PlanChange {
	t.Helper()
	return apitest.CommandCall(t, http.MethodPut, "/api/v2/issues/"+issue+"/claim", map[string]any{})
}

const questionClaimSQL = `update issues set
	claimed_by = case when $2::text = '' then null else jsonb_build_object('kind', split_part($2, ':', 1), 'id', split_part($2, ':', 2)) end,
	claimed_at = case when $2::text = '' then null else now() end where key = $1`

const failingListenerWords = "ghs_" + "canaryOfTheListenersFailure"

type claimQuestionListener struct {
	url   string
	asked chan string
	hook  atomic.Pointer[func(context.Context, string) error]
	free  atomic.Int32
}

func newClaimQuestionListener(t *testing.T) *claimQuestionListener {
	t.Helper()
	listener := &claimQuestionListener{asked: make(chan string, 64)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, found := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		if r.Method != http.MethodGet || !found {
			http.NotFound(w, r)
			return
		}
		listener.asked <- session
		if hook := listener.hook.Load(); hook != nil {
			if err := (*hook)(r.Context(), session); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if session == "s-failing" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"`+failingListenerWords+`"}`)
			return
		}
		apitest.WriteSessionRecord(t, w, `[{"session_id":"s-live","title":"working"},{"session_id":"s-live-2","title":"working"},{"session_id":"s-live-3","title":"working"}]`, session)
	}))
	testcleanup.Add(t, server.Close)
	listener.url = server.URL
	return listener
}

func (l *claimQuestionListener) watch(t *testing.T, database *store.Store, run, issue string, moves []string) {
	t.Helper()
	var moved atomic.Int32
	hook := func(ctx context.Context, _ string) error {
		if _, err := database.Pool.Exec(ctx, `select 1 from going_runs where id = $1::uuid for no key update nowait`, run); err != nil {
			t.Errorf("lock the run's row while the listener is asked: %v", err)
		} else {
			l.free.Add(1)
		}
		var readErr error
		var open []string
		testwait.Until(t, "the listener question to hold no open transaction", func() ([]string, bool) {
			if ctx.Err() != nil {
				return open, true
			}
			readErr = database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(state || ': ' || left(query, 120)), '{}')
				from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
					and backend_type = 'client backend' and xact_start is not null`).Scan(&open)
			return open, readErr != nil || len(open) == 0
		})
		if readErr != nil {
			t.Errorf("look for an open transaction while the listener is asked: %v", readErr)
			return readErr
		}
		if len(open) != 0 {
			t.Errorf("the listener was asked while transactions stood open: %q", open)
			return ctx.Err()
		}
		if next := int(moved.Add(1)) - 1; next < len(moves) {
			_, err := database.Pool.Exec(ctx, questionClaimSQL, issue, moves[next])
			return err
		}
		return nil
	}
	l.hook.Store(&hook)
}

func (l *claimQuestionListener) requireAsked(t *testing.T, want ...string) {
	t.Helper()
	var got []string
	for len(l.asked) > 0 {
		got = append(got, <-l.asked)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the listener was asked about %v, want %v", got, want)
	}
	if free := int(l.free.Load()); free != len(want) {
		t.Errorf("the run's row was free at %d of %d listener questions", free, len(want))
	}
}

func approvedClaimRows(t *testing.T, w testserver.CommandWitness, listener *claimQuestionListener, changes ...agentwire.PlanChange) (*agentwire.ClaimedRun, int, agentwire.Client) {
	t.Helper()
	path, client := w.Propose(t, "Claim the held issues", changes...)
	plan := w.ReadPlan(t, path)
	ticks, rows := make([]apitest.CommandTick, len(plan.Rows)), make([]int, len(plan.Rows))
	for index := range plan.Rows {
		ticks[index], rows[index] = apitest.CommandTick{Row: index, Tick: true}, index
	}
	apitest.RequireCommandStatus(t, "approve the claims", w.Review(t, path, plan, ticks...), http.StatusOK)
	if stored := w.ReadPlan(t, path); stored.State != "approved" {
		t.Fatalf("the reviewed plan is %s, want approved", stored.State)
	}
	listener.requireAsked(t)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, rows)
	return run, step, client
}

func runClaimRow(t *testing.T, client agentwire.Client, run *agentwire.ClaimedRun, step, index int) string {
	t.Helper()
	outcome, _ := claimRowAnswer(t, client, run, step, index)
	return outcome
}

func claimRowAnswer(t *testing.T, client agentwire.Client, run *agentwire.ClaimedRun, step, index int) (outcome, message string) {
	t.Helper()
	row := run.Rows[index]
	answer, err := client.Call(testwait.Context(t), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step + index, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	if answered := fmt.Sprintf("%+v %v", answer, err); strings.Contains(answered, failingListenerWords) {
		t.Errorf("claim row %d's answer repeats the listener's words: %s", index, answered)
	}
	var refused *agentwire.Error
	switch {
	case errors.As(err, &refused):
		return strings.TrimSpace(refused.Code + " " + refused.Reason), refused.Message
	case err != nil:
		t.Fatalf("run claim row %d: %v", index, err)
	}
	return strings.TrimSpace(fmt.Sprintf("%d %s", answer.Status, apitest.RefusalCode(answer.Body))), ""
}

func requireClaimHolder(t *testing.T, database *store.Store, issue, want string) {
	t.Helper()
	var holder string
	err := database.Pool.QueryRow(t.Context(), `select coalesce(claimed_by->>'kind', '') || ':' || coalesce(claimed_by->>'id', '')
		from issues where key = $1`, issue).Scan(&holder)
	if err != nil || holder != want {
		t.Errorf("the claim of %s is held by %q, %v; want %q", issue, holder, err, want)
	}
}

// TestAClaimRowsRunJudgesASessionHolderByTheListenersAnswer: the plan call and the approval of a
// claim of an issue a session holds ask the listener nothing. When the approved row runs, the claim
// route asks the listener about each session holder it reads, with the run's row free and no
// transaction open, and answers by what the listener says: a live holder keeps the issue, a
// person who takes the issue while it is asked keeps it and the row waits with that holder, a
// holder that moves twice while it is asked is contended, and a gone holder, a release or a move to
// the caller lets the claim land. The claim takes the issue from no holder the row did not show: one
// that took it while the listener was asked keeps it, gone or not, and the row waits with it.
func TestAClaimRowsRunJudgesASessionHolderByTheListenersAnswer(t *testing.T) {
	t.Parallel()
	alice := "user:" + apitest.CommandWitnessAlice
	issueClaimed, contended := "409 "+apicode.IssueClaimed.Name(), apicode.AgentCallFailed.FrameName()+" "+apicode.ClaimContended.Name()
	for _, tc := range []struct {
		name, holder string
		moves, asked []string
		outcomes     []string
		held         string
	}{
		{"a live holder keeps the issue", "s-live", nil, []string{"s-live"}, []string{issueClaimed}, "session:s-live"},
		{"a gone holder holds nothing", "s-gone", nil, []string{"s-gone"}, []string{"200"}, alice},
		{"a holder that releases while the listener is asked holds nothing", "s-live", []string{""}, []string{"s-live"}, []string{"200"}, alice},
		{"a holder that moves once is judged again, and the row waits with it", "s-live", []string{"session:s-gone"}, []string{"s-live", "s-gone"},
			[]string{apicode.AgentRowWaits.FrameName()}, "session:s-gone"},
		{"a gone holder that another gone holder replaces leaves the row waiting", "s-gone", []string{"session:s-gone-2"}, []string{"s-gone", "s-gone-2"},
			[]string{apicode.AgentRowWaits.FrameName()}, "session:s-gone-2"},
		{"a holder that moves twice is refused as contended", "s-live", []string{"session:s-live-2", "session:s-live-3"}, []string{"s-live", "s-live-2"},
			[]string{contended}, "session:s-live-3"},
		{"a holder that moves to a person waits for the person", "s-live", []string{"user:carol"}, []string{"s-live"}, []string{apicode.AgentRowWaits.FrameName()}, "user:carol"},
		{"a holder that moves to the caller permits the claim", "s-live", []string{alice}, []string{"s-live"}, []string{"200"}, alice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newClaimQuestionListener(t)
			w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Held by a session")
			apitest.SeedExec(t, w.Db, "give the issue's claim to a session", questionClaimSQL, issue, "session:"+tc.holder)
			run, step, client := approvedClaimRows(t, w, listener, e4Claim(t, issue))
			listener.watch(t, w.Db, run.ID, issue, tc.moves)
			for try, want := range tc.outcomes {
				if got := runClaimRow(t, client, run, step, 0); got != want {
					t.Errorf("try %d of the claim row answered %q, want %q", try+1, got, want)
				}
			}
			listener.requireAsked(t, tc.asked...)
			requireClaimHolder(t, w.Db, issue, tc.held)
			if tc.outcomes[0] != apicode.AgentRowWaits.FrameName() {
				return
			}
			shown := w.ReadPlan(t, apitest.CommandBarRuns+"/"+run.ID)
			if shown.State != "waiting" || shown.Rows[0].Claim == nil || shown.Rows[0].Claim.Kind+":"+shown.Rows[0].Claim.ID != tc.held {
				t.Errorf("the plan is %s with the claim %+v, want it waiting with the holder %s", shown.State, shown.Rows[0].Claim, tc.held)
			}
		})
	}
}

// TestALaterClaimRowReleasesWhatThePlansEarlierRowClaimed: what a plan's own earlier row wrote is no
// other holder, so a release after the plan's own claim lands.
func TestALaterClaimRowReleasesWhatThePlansEarlierRowClaimed(t *testing.T) {
	t.Parallel()
	listener := newClaimQuestionListener(t)
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Claimed and released by one plan")
	apitest.SeedExec(t, w.Db, "give the issue's claim to a session", questionClaimSQL, issue, "session:s-gone")
	run, step, client := approvedClaimRows(t, w, listener, e4Claim(t, issue),
		apitest.CommandCall(t, http.MethodDelete, "/api/v2/issues/"+issue+"/claim", map[string]any{}))
	listener.watch(t, w.Db, run.ID, issue, nil)
	for index := range 2 {
		if got := runClaimRow(t, client, run, step, index); got != "200" {
			t.Errorf("claim row %d answered %q, want 200", index, got)
		}
	}
	listener.requireAsked(t, "s-gone")
	requireClaimHolder(t, w.Db, issue, ":")
}

// TestAClaimRowPromisesAnUndoOnlyWhereUndoCanGiveTheClaimBack: Undo releases a claim or takes it
// again for the person who undoes, and never claims an issue for another. A claim row, and the run
// that made it, promise an Undo only where that reaches the claim the issue had before the change.
func TestAClaimRowPromisesAnUndoOnlyWhereUndoCanGiveTheClaimBack(t *testing.T) {
	t.Parallel()
	alice := "user:" + apitest.CommandWitnessAlice
	for _, tc := range []struct {
		name, method, holder string
		undoes               bool
		undone               string
	}{
		{"a claim of an issue a gone session held", http.MethodPut, "session:s-gone", false, alice},
		{"a claim of a free issue", http.MethodPut, "", true, ":"},
		{"a release of the person's own claim", http.MethodDelete, alice, true, alice},
		{"a release of another person's claim", http.MethodDelete, "user:carol", false, ":"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newClaimQuestionListener(t)
			w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Claimed before the change")
			apitest.SeedExec(t, w.Db, "give the issue's claim to its holder before the change", questionClaimSQL, issue, tc.holder)
			path, _ := w.Propose(t, "Change the claim",
				apitest.CommandCall(t, tc.method, "/api/v2/issues/"+issue+"/claim", map[string]any{}))
			plan := w.ReadPlan(t, path)
			if plan.Rows[0].Undoable != tc.undoes {
				t.Errorf("the row says it can be undone: %t, want %t", plan.Rows[0].Undoable, tc.undoes)
			}
			apitest.RequireCommandStatus(t, "approve the change", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			w.PlannerCarriesOut(t, time.Hour)
			run := w.Reaches(t, path, "done")
			w.RequireRowsDone(t, run, 1)
			if run.Undoable != tc.undoes {
				t.Errorf("the run offers an Undo: %t, want %t", run.Undoable, tc.undoes)
			}
			undone := w.Undo(t, path, http.StatusOK)
			if len(undone.Lines) != 1 || len(undone.Lines[0].Fields) != 1 || undone.Lines[0].Fields[0].OK != tc.undoes {
				t.Errorf("the Undo answered %+v, want the claim taken back: %t", undone.Lines, tc.undoes)
			}
			requireClaimHolder(t, w.Db, issue, tc.undone)
		})
	}
}

// TestAFailedHolderReadLeavesTheClaimRowToTheNextHolder: a claim row whose holder cannot be read
// fails its call without a refusal. The holder moved to a gone session while the listener was
// asked, so the next try refuses nothing and shows the person the plan again with the holder the
// issue has then; once the person approves it, the row's run judges that holder and the claim lands.
func TestAFailedHolderReadLeavesTheClaimRowToTheNextHolder(t *testing.T) {
	t.Parallel()
	listener := newClaimQuestionListener(t)
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Held by a session")
	apitest.SeedExec(t, w.Db, "give the issue's claim to a session", questionClaimSQL, issue, "session:s-failing")
	path, client := w.Propose(t, "Claim the held issue", e4Claim(t, issue))
	plan := w.ReadPlan(t, path)
	tick := apitest.CommandTick{Row: 0, Tick: true}
	apitest.RequireCommandStatus(t, "approve the claim", w.Review(t, path, plan, tick), http.StatusOK)
	listener.requireAsked(t)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	listener.watch(t, w.Db, run.ID, issue, []string{"session:s-gone"})
	for try, want := range []string{apicode.AgentCallFailed.FrameName() + " " + apicode.EnvoyUnavailable.Name(), apicode.AgentRowWaits.FrameName()} {
		if got := runClaimRow(t, client, run, step, 0); got != want {
			t.Errorf("try %d of the claim row answered %q, want %q", try+1, got, want)
		}
	}
	requireClaimHolder(t, w.Db, issue, "session:s-gone")
	fresh := w.ReadPlan(t, path)
	if fresh.State != "waiting" || fresh.Version == plan.Version || len(fresh.Rows) != 1 || fresh.Rows[0].State != "waiting" ||
		!bytes.Contains(fresh.Rows[0].Before, []byte("s-gone")) {
		t.Fatalf("after the holder moved the plan is %+v, want it shown again, waiting, with the holder s-gone", fresh)
	}
	apitest.RequireCommandStatus(t, "approve the claim of the next holder", w.Review(t, path, fresh, tick), http.StatusOK)
	resumed, resumedStep := apitest.ClaimCommandRows(t, client, run.ID, []int{0})
	if got := runClaimRow(t, client, resumed, resumedStep, 0); got != "200" {
		t.Errorf("the reviewed claim row answered %q, want 200", got)
	}
	listener.requireAsked(t, "s-failing", "s-gone")
	requireClaimHolder(t, w.Db, issue, "user:"+apitest.CommandWitnessAlice)
}

// TestTheApprovalOfAClaimRowAsksTheListenerNothing: the approval of a claim row reads the issue's
// holder from the issue alone and asks the listener nothing, so no transaction stands open on an
// answer of the listener; the row's run judges the holder. A holder that has not moved since the
// plan, or whose session only took a new title, which names the holder and is no part of what the
// person approved, leaves the plan approved, and one that moved since, once or twice, shows the plan
// again, waiting, with the holder the issue has.
func TestTheApprovalOfAClaimRowAsksTheListenerNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		moves []string
		held  string
	}{
		{"the holder stays gone", nil, ""},
		{"the holder moves once", []string{"session:s-gone-2"}, "s-gone-2"},
		{"the holder moves twice", []string{"session:s-gone-2", "session:s-gone-3"}, "s-gone-3"},
		{"the holder's session takes a new title", []string{"title:Ferry crew", "title:Harbour crew"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newClaimQuestionListener(t)
			w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Held by a session that is gone")
			apitest.SeedExec(t, w.Db, "give the issue's claim to a session", questionClaimSQL, issue, "session:s-gone")
			path, _ := w.Propose(t, "Claim the issue", e4Claim(t, issue))
			plan := w.ReadPlan(t, path)
			listener.watch(t, w.Db, plan.Run, issue, nil)
			for _, move := range tc.moves {
				if title, retitled := strings.CutPrefix(move, "title:"); retitled {
					apitest.SeedExec(t, w.Db, "give the holder's session a new title before the approval", `update issues set
						claimed_by = claimed_by || jsonb_build_object('origin', jsonb_build_object('session_title', $2::text)) where key = $1`, issue, title)
					continue
				}
				apitest.SeedExec(t, w.Db, "move the issue's claim before the approval", questionClaimSQL, issue, move)
			}
			apitest.RequireCommandStatus(t, "review the claim", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			stored := w.ReadPlan(t, path)
			want := "approved"
			if tc.held != "" {
				want = "waiting"
				if stored.Rows[0].Claim == nil || stored.Rows[0].Claim.ID != tc.held {
					t.Errorf("the refreshed claim = %+v, want %s", stored.Rows[0].Claim, tc.held)
				}
			}
			if stored.State != want {
				t.Errorf("reviewed plan state = %s, want %s", stored.State, want)
			}
			listener.requireAsked(t)
		})
	}
}

func TestAnApprovedClaimAsksTheListenerWithNoTransactionOpen(t *testing.T) {
	t.Parallel()
	const renamed = "Renamed while the listener is asked"
	for _, tc := range []struct {
		name   string
		moves  []string
		lands  bool
		holder string
		asked  []string
	}{
		{"the holder stays gone", nil, true, apitest.CommandWitnessAlice, []string{"s-gone"}},
		{"the holder releases the issue", []string{""}, true, apitest.CommandWitnessAlice, []string{"s-gone"}},
		{"a live session takes the issue", []string{"session:s-live"}, false, "s-live", []string{"s-gone", "s-live"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newClaimQuestionListener(t)
			w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Held by a session that is gone")
			apitest.SeedExec(t, w.Db, "give the issue's claim to a session", questionClaimSQL, issue, "session:s-gone")
			path, client := w.Propose(t, "Claim the issue", e4Claim(t, issue))
			plan := w.ReadPlan(t, path)
			apitest.RequireCommandStatus(t, "approve the claim", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			listener.requireAsked(t)
			run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
			listener.watch(t, w.Db, plan.Run, issue, tc.moves)
			watched := *listener.hook.Load()
			hook := func(ctx context.Context, session string) error {
				rename := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]string{"title": renamed}, "")
				answer := httptest.NewRecorder()
				w.Alice.ServeHTTP(answer, rename.WithContext(ctx))
				if answer.Code != http.StatusOK {
					t.Errorf("rename the issue while the listener is asked: HTTP %d %s", answer.Code, answer.Body)
				}
				return watched(ctx, session)
			}
			listener.hook.Store(&hook)
			row := run.Rows[0]
			answer, err := client.Call(testwait.Context(t), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			if !tc.lands {
				apitest.RequireAgentCode(t, err, apicode.AgentRowWaits.FrameName())
				if shown := w.ReadPlan(t, path); shown.State != "waiting" || shown.Rows[0].Claim == nil || shown.Rows[0].Claim.ID != tc.holder {
					t.Errorf("the plan is %s with the claim %+v, want it waiting again with the holder %s", shown.State, shown.Rows[0].Claim, tc.holder)
				}
			} else if err != nil || answer.Status != http.StatusOK {
				t.Fatalf("run the approved claim: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			var title, holder string
			if err := w.Db.Pool.QueryRow(t.Context(), `select title, coalesce(claimed_by->>'id', '') from issues where key = $1`, issue).Scan(&title, &holder); err != nil {
				t.Fatal(err)
			}
			if title != renamed || holder != tc.holder {
				t.Errorf("the issue is %q with the holder %q, want %q with %q", title, holder, renamed, tc.holder)
			}
			listener.requireAsked(t, tc.asked...)
		})
	}
}

// TestAClaimRowRefusedForAHolderThatMovedRunsBeforeALaterRowsFailedRead: approved claim rows run
// in their order, each judged by its own holder, and the second row cannot run first. The first
// row's holder moves from a gone session to a live one while the listener is asked, so the route
// reads it again and refuses the claim, and the row, whose holder is no longer the one it showed,
// waits with the live holder. Once the person approves it, the live holder that the row showed is
// refused, and then the second row's holder cannot be read, so its call fails without a refusal.
func TestAClaimRowRefusedForAHolderThatMovedRunsBeforeALaterRowsFailedRead(t *testing.T) {
	t.Parallel()
	listener := newClaimQuestionListener(t)
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
	first := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Its holder moves while the listener is asked")
	second := testserver.CreateProjectIssue(t, w.Alice, apitest.CommandWitnessProject, "Its holder cannot be read", "")
	apitest.SeedExec(t, w.Db, "give the first claim to a session", questionClaimSQL, first, "session:s-gone")
	apitest.SeedExec(t, w.Db, "give the second claim to a session", questionClaimSQL, second, "session:s-failing")
	run, step, client := approvedClaimRows(t, w, listener, e4Claim(t, first), e4Claim(t, second))
	listener.watch(t, w.Db, run.ID, first, []string{"session:s-live"})
	type claimTry struct {
		index int
		want  string
	}
	runRows := func(run *agentwire.ClaimedRun, step int, tries ...claimTry) {
		t.Helper()
		for _, try := range tries {
			if got := runClaimRow(t, client, run, step, try.index); got != try.want {
				t.Errorf("claim row %d answered %q, want %q", try.index, got, try.want)
			}
		}
	}
	runRows(run, step, claimTry{1, apicode.AgentWriteNotApproved.FrameName()}, claimTry{0, apicode.AgentRowWaits.FrameName()})
	path := apitest.CommandBarRuns + "/" + run.ID
	fresh := w.ReadPlan(t, path)
	if fresh.State != "waiting" || fresh.Rows[0].State != "waiting" || fresh.Rows[0].Claim == nil || fresh.Rows[0].Claim.ID != "s-live" {
		t.Fatalf("after the first holder moved the plan is %s with its first row %s held by %+v, want it waiting with the holder s-live", fresh.State, fresh.Rows[0].State, fresh.Rows[0].Claim)
	}
	apitest.RequireCommandStatus(t, "approve the claims as they show the holders now", w.Review(t, path, fresh,
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	resumed, resumedStep := apitest.ClaimCommandRows(t, client, run.ID, []int{0, 1})
	runRows(resumed, resumedStep, claimTry{1, apicode.AgentWriteNotApproved.FrameName()}, claimTry{0, "409 " + apicode.IssueClaimed.Name()},
		claimTry{1, apicode.AgentCallFailed.FrameName() + " " + apicode.EnvoyUnavailable.Name()})
	listener.requireAsked(t, "s-gone", "s-live", "s-live", "s-failing")
	requireClaimHolder(t, w.Db, first, "session:s-live")
	requireClaimHolder(t, w.Db, second, "session:s-failing")
}

// TestAClaimRowsFailedHolderReadIsAnsweredBeforeALaterRowsRefusal: the plan call and the approval
// of a claim whose holder cannot be read, then an edit of a closed issue's document, ask the
// listener nothing. When the rows run, the claim's call fails without a refusal and its row stays
// approved, so the edit, which a closed issue refuses, cannot run before it.
func TestAClaimRowsFailedHolderReadIsAnsweredBeforeALaterRowsRefusal(t *testing.T) {
	t.Parallel()
	listener := newClaimQuestionListener(t)
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.url})
	document := testserver.SeedCommandDocument(t, w)
	first := testserver.CreateProjectIssue(t, w.Alice, apitest.CommandWitnessProject, "The first row's listener read fails", "")
	apitest.SeedExec(t, w.Db, "the first row's holder cannot be read", questionClaimSQL, first, "session:s-failing")
	path, client := w.Propose(t, "Claim the first issue and edit the second", e4Claim(t, first), document.EditChange(t))
	plan := w.ReadPlan(t, path)
	apitest.SeedExec(t, w.Db, "close the second row's issue", `update issues set closed_at = now() where key = $1`, document.Issue)
	apitest.RequireCommandStatus(t, "approve both rows", w.Review(t, path, plan,
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	if stored := w.ReadPlan(t, path); stored.State != "approved" {
		t.Fatalf("the reviewed plan is %s, want approved", stored.State)
	}
	listener.requireAsked(t)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})
	listener.watch(t, w.Db, run.ID, "", nil)
	got, told := claimRowAnswer(t, client, run, step, 0)
	if want := apicode.AgentCallFailed.FrameName() + " " + apicode.EnvoyUnavailable.Name(); got != want {
		t.Errorf("the claim row answered %q, want %q", got, want)
	}
	if want := "the Envoy listener did not say whether session s-failing is still working"; told != want {
		t.Errorf("the claim row said %q, want %q in Dispatch's own words", told, want)
	}
	if got := runClaimRow(t, client, run, step, 1); got != apicode.AgentWriteNotApproved.FrameName() {
		t.Errorf("the edit row answered %q before the claim row ran, want %s", got, apicode.AgentWriteNotApproved.FrameName())
	}
	listener.requireAsked(t, "s-failing")
}

// TestAPlanCallOfClaimsAsksTheListenerNothing: a plan call reads no claim's holder. It refuses a
// claim of a hidden issue and of a key no issue has as a target this person cannot see, a proposal
// of more changes than a plan holds, and a claim with a body member the claim route does not take;
// it stores two claims of one held issue; and it asks the listener nothing in each.
func TestAPlanCallOfClaimsAsksTheListenerNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, refusal string
		changes       func(t *testing.T, visible, private string) []agentwire.PlanChange
	}{
		{"a private issue", going.PlanTargetRefusal().Reason,
			func(t *testing.T, _, private string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, private)}
			}},
		{"a key no issue has", going.PlanTargetRefusal().Reason,
			func(t *testing.T, _, _ string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, "TAKE-999")}
			}},
		{"more changes than a plan holds", "a plan needs 1 to 50 changes; got 51",
			func(t *testing.T, visible, _ string) []agentwire.PlanChange {
				changes := make([]agentwire.PlanChange, 51)
				for index := range changes {
					changes[index] = e4Claim(t, visible)
				}
				return changes
			}},
		{"a body member the route does not take", "body.bogus is no member this route takes",
			func(t *testing.T, visible, _ string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, visible),
					apitest.CommandCall(t, http.MethodPut, "/api/v2/issues/"+visible+"/claim", map[string]any{"bogus": true})}
			}},
		{"two changes naming one issue", "",
			func(t *testing.T, visible, _ string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, visible), e4Claim(t, visible)}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newClaimQuestionListener(t)
			mux, db, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.url})
			visible := testserver.CreateTestIssue(t, mux, "TAKE", "Held by a session")
			private := testserver.CreateTestIssue(t, mux, "VAULT", "Private and held by a session")
			apitest.SeedExec(t, db, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
			testserver.SeedMember(t, db, deps, "bob", "full", "")
			for _, issue := range []string{visible, private} {
				apitest.SeedExec(t, db, "give the issue's claim to a session", questionClaimSQL, issue, "session:s-live")
			}
			id := e4StartRun(t, mux, db, "bob")
			listener.watch(t, db, id, "", nil)
			client, req := testserver.E4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Claim held issues", Changes: tc.changes(t, visible, private)}
			reply, err := client.Call(testwait.Context(t), req)
			if tc.refusal == "" {
				if err != nil || reply.Status != http.StatusOK {
					t.Fatalf("status=%d body=%s err=%v, want the stored plan", reply.Status, reply.Body, err)
				}
				e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 2, 1})
			} else {
				e4RequirePlanRefusal(t, reply, err, apicode.AgentCallRefused.FrameName(), "")
				var refused *agentwire.Error
				if !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.refusal) {
					t.Errorf("refusal %v, want %q", err, tc.refusal)
				}
				e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			}
			listener.requireAsked(t)
		})
	}
}

func TestThePlansRefusalOfAClearedPriorityNamesNoHiddenParent(t *testing.T) {
	t.Parallel()
	w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
	hidden := testserver.CreateTestIssue(t, w.Alice, "VAULT", "At once, in a private project")
	seen := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "At once, in a public project")
	between := w.NewChild(t, "Between the private issue and the one to clear", hidden)
	apitest.SeedExec(t, w.Db, "give both roots the priority zero", `update issues set priority = 0 where parent_key is null`)
	apitest.SeedExec(t, w.Db, "make VAULT private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, apitest.CommandWitnessAlice)
	w.SaveMode(t, w.Bob, goingrun.ModeAutoReview)
	token := apitest.MintPersonalToken(t, w.Bob, "", "a token without p0", []string{model.ScopePerson}).Token
	for _, row := range []struct {
		title, parent string
		detaches      bool
		named         string
	}{
		{"below the private issue, the priority alone", hidden, false, "an ancestor"},
		{"below the private issue, the parent too", hidden, true, "an ancestor"},
		{"two below the private issue, the priority alone", between, false, "an ancestor"},
		{"below the public issue, the priority alone", seen, false, seen},
	} {
		issue := apitest.CreatedIssue(t, row.title, apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": apitest.CommandWitnessProject, "title": row.title, "parent": row.parent, "priority": 2, "force": true}, "")).Key
		fields := map[string]any{"priority": nil}
		if row.detaches {
			fields["parent"] = nil
		}
		r := w.ProposeReviewedByToken(t, token, "clear the priority of "+issue,
			apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, fields))
		if released := r.Released(); !slices.Equal(released, []int{0}) {
			t.Fatalf("%s: Auto-review released rows %v, want the clear, which the token's own credential writes", row.title, released)
		}
		write := r.Answer.Run[0]
		answer, err := r.Client.Call(t.Context(), agentwire.CallRequest{Run: r.Request.Run, LeaseToken: r.Request.LeaseToken,
			Step: 2, Call: 1, Kind: agentwire.KindRoute, Row: &write.PlanRow, Tool: write.Tool, Arguments: write.Arguments})
		said := string(answer.Body)
		if err != nil || answer.Status != http.StatusForbidden || !strings.Contains(said, apicode.OAuthScopeRequired.Name()) ||
			!strings.Contains(said, "would take priority 0 from "+row.named+",") || strings.Contains(said, hidden) {
			t.Errorf("%s: the clear is answered %d %q (%v), want %s that names %s and never %s",
				row.title, answer.Status, said, err, apicode.OAuthScopeRequired.Name(), row.named, hidden)
		}
		apitest.RequireTaken(t, "stop the run", apitest.DispatchRequest(t, w.Bob, http.MethodPut, r.Path+"/state",
			map[string]string{"state": "stopped"}, ""), http.StatusOK)
	}
}

// TestAClearATokenWithoutP0ProposedIsCarriedOutWithThePersonsRightsOnceTheyApproveIt is the rule
// beside TestThePlansRefusalOfAClearedPriorityNamesNoHiddenParent: the person's approval at their own
// sign-in moves the run's grant to that sign-in, so the approved write is made with the person's rights.
func TestAClearATokenWithoutP0ProposedIsCarriedOutWithThePersonsRightsOnceTheyApproveIt(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	seen := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "At once, in a public project")
	apitest.SeedExec(t, w.Db, "give the root the priority zero", `update issues set priority = 0 where parent_key is null`)
	token := apitest.MintPersonalToken(t, w.Bob, "", "a token without p0", []string{model.ScopePerson}).Token
	issue := apitest.CreatedIssue(t, "below the public issue", apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.CommandWitnessProject, "title": "Below the public issue", "parent": seen, "priority": 2, "force": true}, "")).Key
	run, client, err := proposeChange(t, w, token, apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"priority": nil}))
	if err != nil {
		t.Fatalf("propose the clear: %v", err)
	}
	path := apitest.CommandBarRuns + "/" + run
	plan := apitest.DecodeBody[goingplan.Plan](t, apitest.DispatchRequest(t, w.Bob, http.MethodGet, path+"/plan", nil, ""))
	apitest.RequireTaken(t, "approve the clear", apitest.DispatchRequest(t, w.Bob, http.MethodPut, path+"/plan-review", map[string]any{
		"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []any{map[string]any{"row": 0, "tick": true}},
	}, ""), http.StatusOK)
	claimed, step := apitest.ClaimCommandRows(t, client, run, []int{0})
	change := claimed.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: claimed.ID, LeaseToken: claimed.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &change.PlanRow, Tool: change.Tool, Arguments: change.Arguments})
	if err != nil || answer.Status < 200 || answer.Status >= 300 {
		t.Errorf("the approved clear is answered %d %s (%v), want it carried out with the person's rights", answer.Status, answer.Body, err)
	}
	var priority *int
	if err := w.Db.Pool.QueryRow(t.Context(), `select priority from issues where key = $1`, issue).Scan(&priority); err != nil || priority != nil {
		t.Errorf("%s holds the priority %v (%v) after the approved clear, want none of its own", issue, priority, err)
	}
	apitest.RequireTaken(t, "stop the run", apitest.DispatchRequest(t, w.Bob, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
}
