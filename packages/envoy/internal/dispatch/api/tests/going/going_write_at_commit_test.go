//go:build testhooks

package going_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heldTitle    = "Ferry timetable"
	renamedTitle = "Winter ferry timetable"
	signInEnded  = "409 GOING_PLAN_CHANGED"
)

func holdIssueWhenSent(t *testing.T, w testserver.CommandWitness, sends func(*http.Request, []byte) bool) (<-chan string, func()) {
	t.Helper()
	holder, err := w.Db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	held := make(chan string, 1)
	var once sync.Once
	routes, holding := testserver.GoingWritesOf(w.Server).Handler(), http.NewServeMux()
	holding.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the body of %s %s: %v", r.Method, r.URL.Path, err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if key, issue := strings.CutPrefix(r.URL.Path, "/api/v2/issues/"); issue && sends(r, body) {
			once.Do(func() {
				if _, err := holder.Exec(t.Context(), `select 1 from issues where key = $1 for update`, key); err != nil {
					t.Errorf("hold %s: %v", key, err)
				}
				held <- key
			})
		}
		routes.ServeHTTP(out, r)
	})
	testserver.GoingWritesOf(w.Server).Put(holding)
	return held, func() {
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func endSignInWhileHeld(t *testing.T, w testserver.CommandWitness, held <-chan string, let func(), signsOut bool) {
	t.Helper()
	testwait.Receive(t, "the write to reach its route", held)
	apitest.AwaitLockWaiters(t, w.Db, 1)
	if signsOut {
		if err := peoplestore.NewPgSessionStore(w.Db.Pool).RevokeSessions(t.Context(), apitest.CommandWitnessAlice); err != nil {
			t.Fatal(err)
		}
	}
	let()
}

func patches(r *http.Request, _ []byte) bool { return r.Method == http.MethodPatch }

func approvedRename(t *testing.T, w testserver.CommandWitness) (key, path string) {
	t.Helper()
	key = testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, heldTitle)
	path, _ = w.Propose(t, "rename it", apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"title": renamedTitle}))
	apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	return key, path
}

func runIDOf(path string) string { return strings.TrimPrefix(path, apitest.CommandBarRuns+"/") }

func TestAnApprovedCallWhoseSignInEndsWhileItWaitsForALockWritesNothing(t *testing.T) {
	t.Parallel()
	for _, signsOut := range []bool{true, false} {
		t.Run(fmt.Sprintf("signs out: %t", signsOut), func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			key, path := approvedRename(t, w)
			written := w.RecordWrites()
			held, let := holdIssueWhenSent(t, w, patches)
			done := w.PlannerCarriesOutAside(t, lastTryAtOnce)
			endSignInWhileHeld(t, w, held, let, signsOut)
			testwait.Receive(t, "the planner to stop", done)
			title := w.IssueTitle(t, key)
			landed := apitest.CountRows(t, w.Db, `select count(*) from going_plan_landings where run_id = $1::uuid`, runIDOf(path))
			t.Logf("the call answered %v; %s is titled %q; the run keeps %d landings", written(), key, title, landed)
			if !signsOut {
				if title != renamedTitle || landed != 1 {
					t.Fatalf("control: with the sign-in standing %s is titled %q and the run keeps %d landings, want %q and one", key, title, landed, renamedTitle)
				}
				return
			}
			if title != heldTitle || landed != 0 || !slices.Equal(written(), []string{signInEnded}) {
				t.Fatalf("after the sign-in ended behind the lock %s is titled %q, the run keeps %d landings and the call answered %v; want %q, none and %s",
					key, title, landed, written(), heldTitle, signInEnded)
			}
		})
	}
}

func TestAnUndoWhoseSignInEndsWhileItWaitsForALockWritesNothing(t *testing.T) {
	t.Parallel()
	for _, signsOut := range []bool{true, false} {
		t.Run(fmt.Sprintf("signs out: %t", signsOut), func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			key, path := approvedRename(t, w)
			w.PlannerCarriesOut(t, lastTryAtOnce)
			w.Reaches(t, path, "done")
			written := w.RecordWrites()
			held, let := holdIssueWhenSent(t, w, patches)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				res := httptest.NewRecorder()
				w.Alice.ServeHTTP(res, httptest.NewRequest(http.MethodPut, path+"/reversal", nil))
				answered <- res
			}()
			endSignInWhileHeld(t, w, held, let, signsOut)
			res := testwait.Receive(t, "the Undo to answer", answered)
			title := w.IssueTitle(t, key)
			reversed := apitest.CountRows(t, w.Db, `select count(*) from going_plan_landings where run_id = $1::uuid and reversal is not null`, runIDOf(path))
			t.Logf("the Undo answered %d %s; its write answered %v; %s is titled %q; the run keeps %d reversals", res.Code, res.Body, written(), key, title, reversed)
			if !signsOut {
				if res.Code != http.StatusOK || title != heldTitle || reversed != 1 {
					t.Fatalf("control: with the sign-in standing the Undo answered %d, %s is titled %q and the run keeps %d reversals; want 200, %q and one",
						res.Code, key, title, reversed, heldTitle)
				}
				return
			}
			if res.Code < http.StatusBadRequest || title != renamedTitle || reversed != 0 || len(written()) != 1 || !strings.HasPrefix(written()[0], "401 ") {
				t.Fatalf("after the sign-in ended behind the lock the Undo answered %d, its write %v, %s is titled %q and the run keeps %d reversals; want a refusal, 401, %q and none",
					res.Code, written(), key, title, reversed, renamedTitle)
			}
		})
	}
}

func TestAFiledIssuesRouteWhoseSignInEndsWhileItWaitsForALockWritesNothing(t *testing.T) {
	t.Parallel()
	for _, signsOut := range []bool{true, false} {
		t.Run(fmt.Sprintf("signs out: %t", signsOut), func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
			session := "ses-0000000000000000000000000001"
			api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Session: session})
			written := w.RecordWrites()
			held, let := holdIssueWhenSent(t, w, func(r *http.Request, body []byte) bool {
				return r.Method == http.MethodPatch && bytes.Contains(body, []byte(`"route"`))
			})
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)
			path := w.Ask(t, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
			endSignInWhileHeld(t, w, held, let, signsOut)
			var state string
			testwait.Until(t, "the run to end", func() (string, bool) {
				if err := w.Db.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1::uuid`, runIDOf(path)).Scan(&state); err != nil {
					t.Fatal(err)
				}
				return state, goingrun.Ended(state)
			})
			made := w.Filed(t, newIssueTitle)
			route := w.RouteOf(t, made.Key)
			t.Logf("the run ended %s; its writes answered %v; %s is routed %q", state, written(), made.Key, route)
			if !signsOut {
				if want := "session:" + session; state != "done" || route != want {
					t.Fatalf("control: with the sign-in standing the run ended %s and %s is routed %q; want done and %q", state, made.Key, route, want)
				}
				return
			}
			if route != "" || !slices.Contains(written(), signInEnded) {
				t.Fatalf("after the sign-in ended behind the lock %s is routed %q and the writes answered %v; want no route and %s", made.Key, route, written(), signInEnded)
			}
		})
	}
}

func TestAWriteOfTheBarThatHandsOverNoCheckAtCommitIsRefused(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	key, path := approvedRename(t, w)
	_, listener := testserver.AgentOf(w.Server, t.Context())
	alice := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredential, Proven: true}
	caller := core.GoingBarCaller(alice, true, runIDOf(path))
	call := goingplan.Call{Method: http.MethodPatch, Path: "/api/v2/issues/" + key, Body: []byte(`{"title":"` + renamedTitle + `"}`)}
	answer, _, _ := core.ServeGoingWriteForTest(listener.S, t.Context(), caller, call, nil, nil)
	if title := w.IssueTitle(t, key); answer.Status != http.StatusInternalServerError || title != heldTitle {
		t.Fatalf("a write that hands over no check answered %d %s and left %s titled %q; want 500 and %q", answer.Status, answer.Body, key, title, heldTitle)
	}
	answer, _, _ = core.ServeGoingWriteForTest(listener.S, t.Context(), caller, call, nil, func(context.Context, pgx.Tx) error { return nil })
	if title := w.IssueTitle(t, key); answer.Status != http.StatusOK || title != renamedTitle {
		t.Fatalf("control: the same write with a check that passes answered %d %s and left %s titled %q; want 200 and %q", answer.Status, answer.Body, key, title, renamedTitle)
	}
}
