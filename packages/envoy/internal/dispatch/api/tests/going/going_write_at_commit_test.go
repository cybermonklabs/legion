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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heldTitle    = "Ferry timetable"
	renamedTitle = "Winter ferry timetable"
	planChanged  = "409 GOING_PLAN_CHANGED"
)

func holdWhenSent(t *testing.T, w testserver.CommandWitness, holds func(*http.Request, []byte) (statement, key string, held bool)) (<-chan string, func()) {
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
		if statement, key, hold := holds(r, body); hold {
			once.Do(func() {
				if _, err := holder.Exec(t.Context(), statement, key); err != nil {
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

const (
	holdIssue   = `select 1 from issues where key = $1 for update`
	holdComment = `select 1 from comments where id = $1::uuid for update`
	holdProject = `select 1 from projects where key = $1 for update`
)

func commentsOn(r *http.Request, _ []byte) (string, string, bool) {
	rest, issue := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
	key, comments := strings.CutSuffix(rest, "/comments")
	return holdIssue, key, issue && comments && r.Method == http.MethodPost
}

func deletesComment(r *http.Request, _ []byte) (string, string, bool) {
	id, comment := strings.CutPrefix(r.URL.Path, "/api/v2/comments/")
	return holdComment, id, comment && r.Method == http.MethodDelete
}

func approvedRename(t *testing.T, w testserver.CommandWitness) (key, path string) {
	t.Helper()
	key = testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, heldTitle)
	path, _ = w.Propose(t, "rename it", apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+key, map[string]any{"title": renamedTitle}))
	apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	return key, path
}

func runIDOf(path string) string { return strings.TrimPrefix(path, apitest.CommandBarRuns+"/") }

// TestAnApprovedCallWhoseSignInEndsWhileItWaitsForALockWritesNothing: an approved row of a route that
// keeps no issue change of its own checks, at the commit of its write, the plan's approval and the
// run's grant, whatever approved the plan: a sign-in, the front door's assertion, a personal token
// or Auto-review. Where the grant ends while the write waits for a lock, the write commits nothing
// and answers 409 GOING_PLAN_CHANGED, and the call answers GRANT_ENDED with the grant's reason. A
// row that Auto-review released keeps its issue change in the route's own transaction, which checks
// the grant there; its write answers the same, and the server logs no failure of a handler.
func TestAnApprovedCallWhoseSignInEndsWhileItWaitsForALockWritesNothing(t *testing.T) {
	t.Parallel()
	for _, approver := range []struct {
		name, reason string
		approvedAs   func(*testing.T, testserver.CommandWitness, string)
		end          func(*testing.T, testserver.CommandWitness, string)
	}{
		{"sign-in", apiMoveGoing.GoingGrantSessionEndedForTest, func(*testing.T, testserver.CommandWitness, string) {}, signOut},
		{"front door", apiMoveGoing.GoingGrantMembershipEndedForTest, approvedBehindTheFrontDoor, endMembership},
		{"personal token", apiMoveGoing.GoingGrantTokenRevokedForTest, approvedByToken, revokeRunToken},
		{"auto_review", apiMoveGoing.GoingGrantSessionEndedForTest, approvedByAutoReview, signOut},
	} {
		for _, ends := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, grant ends: %t", approver.name, ends), func(t *testing.T) {
				t.Parallel()
				const words = "The ferry waits behind the lock."
				c := startCommandCall(t, words)
				approver.approvedAs(t, c.W, c.Id)
				written := c.W.RecordWrites()
				held, let := holdWhenSent(t, c.W, commentsOn)
				row := c.Run.Rows[0]
				request := agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
					Step: c.Step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
				answered := e4CallPlanAsynchronously(t.Context(), c.Client, request)
				testwait.Receive(t, "the write to reach its route", held)
				apitest.AwaitLockWaiters(t, c.W.Db, 1)
				if ends {
					approver.end(t, c.W, c.Id)
				}
				let()
				got := testwait.Receive(t, "the call to answer", answered)
				answer, err := got.answer, got.err
				made := c.Comments(t, words)
				landed := apitest.CountRows(t, c.W.Db, `select count(*) from going_plan_landings where run_id = $1::uuid`, c.Id)
				t.Logf("the call answered %d %s, error %v; its write answered %v; it made %d comments; the run keeps %d landings", answer.Status, answer.Body, err, written(), made, landed)
				if !ends {
					if made != 1 || landed != 1 {
						t.Fatalf("control: with the %s's grant standing the call made %d comments and the run keeps %d landings, want one of each", approver.name, made, landed)
					}
					return
				}
				if made != 0 || !slices.Equal(written(), []string{planChanged}) {
					t.Fatalf("after the %s's grant ended behind the lock the call made %d comments and the write answered %v; want none and %s", approver.name, made, written(), planChanged)
				}
				requireGrantEnded(t, "after the "+approver.name+"'s grant ended behind the lock the call", answer, err, approver.reason)
				again, err := c.Client.Call(t.Context(), request)
				requireGrantEnded(t, "the same call asked again", again, err, approver.reason)
				if made, landed := c.Comments(t, words), apitest.CountRows(t, c.W.Db, `select count(*) from going_plan_landings where run_id = $1::uuid`, c.Id); made != 0 || landed != 0 {
					t.Fatalf("the same call asked again made %d comments and the run keeps %d landings; want none and none", made, landed)
				}
			})
		}
	}
	for _, grant := range []struct {
		name, reason string
		byToken      bool
		end          func(*testing.T, testserver.CommandWitness, string)
	}{
		{"sign-in", apiMoveGoing.GoingGrantSessionEndedForTest, false, signOut},
		{"membership", apiMoveGoing.GoingGrantMembershipEndedForTest, false, endMembership},
		{"personal token", apiMoveGoing.GoingGrantTokenRevokedForTest, true, revokeRunToken},
	} {
		for _, ends := range []bool{true, false} {
			t.Run(fmt.Sprintf("Auto-review releases a rename, %s ends: %t", grant.name, ends), func(t *testing.T) {
				t.Parallel()
				w, _ := testserver.NewAutoReviewWitness(t, map[string]string{"row_0": "yes"})
				logged, logger := apitest.ServerLog()
				api.ServerDepsForTest(w.Server).Logger = logger
				key := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, heldTitle)
				w.SaveMode(t, w.Alice, goingrun.ModeAutoReview)
				rename := apitest.AutoReviewRename(t, key, renamedTitle)
				var r apitest.AutoReviewed
				if grant.byToken {
					r = w.ProposeReviewedByToken(t, apitest.MintPersonalToken(t, w.Alice, "", "auto starter", nil).Token, "rename it", rename)
				} else {
					r = w.ProposeReviewed(t, "rename it", rename)
				}
				if released := r.Released(); !slices.Equal(released, []int{0}) {
					t.Fatalf("Auto-review released rows %v, want the rename", released)
				}
				written := w.RecordWrites()
				held, let := holdWhenSent(t, w, func(req *http.Request, body []byte) (string, string, bool) {
					issue, renames := strings.CutPrefix(req.URL.Path, "/api/v2/issues/")
					return holdIssue, issue, renames && req.Method == http.MethodPatch && bytes.Contains(body, []byte(`"title"`))
				})
				row := r.Answer.Run[0]
				answered := e4CallPlanAsynchronously(t.Context(), r.Client, agentwire.CallRequest{Run: r.Request.Run, LeaseToken: r.Request.LeaseToken,
					Step: 2, Call: 1, Kind: agentwire.KindRoute, Tool: row.Tool, Arguments: row.Arguments, Row: &row.PlanRow})
				testwait.Receive(t, "the write to reach its route", held)
				apitest.AwaitLockWaiters(t, w.Db, 1)
				if ends {
					grant.end(t, w, r.Request.Run)
				}
				let()
				err := testwait.Receive(t, "the call to answer", answered).err
				title := w.IssueTitle(t, key)
				t.Logf("the call answered error %v; its write answered %v; %s is titled %q", err, written(), key, title)
				if !ends {
					if err != nil || title != renamedTitle {
						t.Fatalf("control: with the %s standing the call answered %v and left %s titled %q; want the rename", grant.name, err, key, title)
					}
					return
				}
				requireNoHandlerFailure(t, "after the "+grant.name+" ended behind the lock", logged)
				if title != heldTitle || !slices.Equal(written(), []string{planChanged}) {
					t.Fatalf("after the %s ended behind the lock %s is titled %q and the write answered %v; want %q and %s",
						grant.name, key, title, written(), heldTitle, planChanged)
				}
				requireGrantEnded(t, "after the "+grant.name+" ended behind the lock the call", agentwire.CallAnswer{}, err, grant.reason)
			})
		}
	}
}

func requireNoHandlerFailure(t *testing.T, when string, logged *apitest.LogBuffer) {
	t.Helper()
	if _, failed := apitest.HandlerErrorLines(logged); len(failed) != 0 {
		t.Errorf("%s the server logged a failure of a handler, which a write it refused is not: %s", when, strings.Join(failed, "\n"))
	}
}

func approvedBehindTheFrontDoor(t *testing.T, w testserver.CommandWitness, run string) {
	t.Helper()
	endNow(t, w, "approve the plan behind the front door", `update going_plans set approver_kind = $2, approver_generation = null, approver_expires_at = null
		where run_id = $1::uuid`, run, goingkit.GoingGrantIAPForTest)
	endNow(t, w, "give the run the grant of the front door's assertion", `update going_run_grants set kind = $2, generation = null, expires_at = null, token_id = null
		where run_id = $1::uuid`, run, goingkit.GoingGrantIAPForTest)
}

func approvedByToken(t *testing.T, w testserver.CommandWitness, run string) {
	t.Helper()
	token := apitest.MintPersonalToken(t, w.Alice, "", "approver", nil)
	endNow(t, w, "approve the plan by the personal token", `update going_plans set approver_kind = $2, approver_generation = null, approver_expires_at = null
		where run_id = $1::uuid`, run, goingkit.GoingGrantTokenForTest)
	endNow(t, w, "give the run the grant of the personal token", `update going_run_grants set kind = $2, generation = null, expires_at = null, token_id = $3::uuid
		where run_id = $1::uuid`, run, goingkit.GoingGrantTokenForTest, token.ID)
}

func approvedByAutoReview(t *testing.T, w testserver.CommandWitness, run string) {
	t.Helper()
	endNow(t, w, "approve the plan by Auto-review", `update going_plans set approver_kind = $2, approver_generation = null, approver_expires_at = null
		where run_id = $1::uuid`, run, apiMoveGoing.GoingApproverAutoReviewForTest)
}

func requireGrantEnded(t *testing.T, what string, answer agentwire.CallAnswer, err error, reason string) {
	t.Helper()
	var refusal *agentwire.Error
	if !errors.As(err, &refusal) || refusal.Code != apicode.AgentGrantEnded.FrameName() || refusal.Reason != reason {
		t.Fatalf("%s answered %d %s, error %v; want the refusal %s for %s, which stops the run", what, answer.Status, answer.Body, err,
			apicode.AgentGrantEnded.FrameName(), reason)
	}
}

func TestAnUndoWhoseSignInEndsWhileItWaitsForALockWritesNothing(t *testing.T) {
	t.Parallel()
	for _, signsOut := range []bool{true, false} {
		t.Run(fmt.Sprintf("signs out: %t", signsOut), func(t *testing.T) {
			t.Parallel()
			const words = "The ferry's Undo waits behind the lock."
			c := startCommandCall(t, words)
			if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusCreated || c.Comments(t, words) != 1 {
				t.Fatalf("the approved call answered %d %s and made %d comments, want one comment", answer.Status, answer.Body, c.Comments(t, words))
			}
			c.W.Stop(t, c.Path)
			written := c.W.RecordWrites()
			held, let := holdWhenSent(t, c.W, deletesComment)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				res := httptest.NewRecorder()
				c.W.Alice.ServeHTTP(res, httptest.NewRequest(http.MethodPut, c.Path+"/reversal", nil))
				answered <- res
			}()
			endSignInWhileHeld(t, c.W, held, let, signsOut)
			res := testwait.Receive(t, "the Undo to answer", answered)
			standing := c.Comments(t, words)
			reversed := apitest.CountRows(t, c.W.Db, `select count(*) from going_plan_landings where run_id = $1::uuid and reversal is not null`, c.Id)
			t.Logf("the Undo answered %d %s; its write answered %v; %d comments stand; the run keeps %d reversals", res.Code, res.Body, written(), standing, reversed)
			if !signsOut {
				if res.Code != http.StatusOK || standing != 0 || reversed != 1 {
					t.Fatalf("control: with the sign-in standing the Undo answered %d, %d comments stand and the run keeps %d reversals; want 200, none and one",
						res.Code, standing, reversed)
				}
				return
			}
			code, _ := testserver.RefusalOf(t, res)
			if res.Code != http.StatusUnauthorized || code != apicode.NoIdentity.Name() || standing != 1 || reversed != 0 || len(written()) != 1 || !strings.HasPrefix(written()[0], "401 ") {
				t.Fatalf("after the sign-in ended behind the lock the Undo answered %d %s, its write %v, %d comments stand and the run keeps %d reversals; want 401 %s, 401, one and none",
					res.Code, code, written(), standing, reversed, apicode.NoIdentity.Name())
			}
		})
	}
}

type filingGrant struct {
	name string
	ask  func(*testing.T, testserver.CommandWitness, apiMoveGoing.GoingRunInputForTest) string
	end  func(*testing.T, testserver.CommandWitness, string)
}

func askAtSignIn(t *testing.T, w testserver.CommandWitness, input apiMoveGoing.GoingRunInputForTest) string {
	t.Helper()
	return runIDOf(w.Ask(t, input))
}

func askBehindTheFrontDoor(t *testing.T, w testserver.CommandWitness, input apiMoveGoing.GoingRunInputForTest) string {
	t.Helper()
	run := askAtSignIn(t, w, input)
	endNow(t, w, "give the run the grant of the front door's assertion", `update going_run_grants set kind = $2, generation = null, expires_at = null, token_id = null
		where run_id = $1::uuid`, run, goingkit.GoingGrantIAPForTest)
	return run
}

func askByToken(t *testing.T, w testserver.CommandWitness, input apiMoveGoing.GoingRunInputForTest) string {
	t.Helper()
	token := apitest.MintPersonalToken(t, w.Alice, "", "command starter", nil)
	created := apitest.AgentRequest(t, w.Handler, http.MethodPost, apitest.CommandBarRuns, input, token.Token)
	apitest.RequireCommandStatus(t, "start a run with the personal token", created, http.StatusCreated)
	return apitest.DecodeBody[struct{ ID string }](t, created).ID
}

func signOut(t *testing.T, w testserver.CommandWitness, _ string) {
	t.Helper()
	if err := peoplestore.NewPgSessionStore(w.Db.Pool).RevokeSessions(t.Context(), apitest.CommandWitnessAlice); err != nil {
		t.Fatal(err)
	}
}

func endMembership(t *testing.T, w testserver.CommandWitness, _ string) {
	t.Helper()
	endNow(t, w, "end the person's membership", `update people set refresh_token = null, confirmed_at = null where email = $1`, apitest.CommandWitnessAlice)
}

func revokeRunToken(t *testing.T, w testserver.CommandWitness, run string) {
	t.Helper()
	endNow(t, w, "revoke the run's personal token", `update agent_tokens set revoked_at = now()
		where id = (select token_id from going_run_grants where run_id = $1::uuid)`, run)
}

func endNow(t *testing.T, w testserver.CommandWitness, what, statement string, arguments ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if tag, err := w.Db.Pool.Exec(ctx, statement, arguments...); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("%s: %s (%v)", what, tag, err)
	}
}

func createsIssue(r *http.Request, _ []byte) (string, string, bool) {
	return holdProject, apitest.CommandWitnessProject, r.Method == http.MethodPost && r.URL.Path == "/api/v2/issues"
}

func routesIssue(r *http.Request, body []byte) (string, string, bool) {
	key, issue := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
	return holdIssue, key, issue && r.Method == http.MethodPatch && bytes.Contains(body, []byte(`"route"`))
}

// TestAFilingRunWhoseGrantEndsWhileItsWriteWaitsForALockWritesNothing: a filing run's plan is approved at
// its start by the grant the run carries, a sign-in, the front door's assertion or a personal token, and
// each of its writes, the new issue and its route to the session that takes new issues, checks that grant
// again at its commit. Where the grant ends while the write waits for a lock, the write commits nothing
// and answers 409 GOING_PLAN_CHANGED, and the server logs no failure of a handler. With the grant
// standing the issue is filed and routed.
func TestAFilingRunWhoseGrantEndsWhileItsWriteWaitsForALockWritesNothing(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name  string
		holds func(*http.Request, []byte) (string, string, bool)
	}{{"create", createsIssue}, {"route", routesIssue}} {
		for _, grant := range []filingGrant{
			{"sign-in", askAtSignIn, signOut},
			{"front door", askBehindTheFrontDoor, endMembership},
			{"personal token", askByToken, revokeRunToken},
		} {
			for _, ends := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, %s ends: %t", write.name, grant.name, ends), func(t *testing.T) {
					t.Parallel()
					w := testserver.NewCommandWitness(t)
					logged, logger := apitest.ServerLog()
					api.ServerDepsForTest(w.Server).Logger = logger
					testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "The ferry's watch")
					session := "ses-0000000000000000000000000001"
					api.ServerNewIssueOverrideForTest(w.Server).Store(&core.NewIssueSettingsForTest{Session: session})
					written := w.RecordWrites()
					held, let := holdWhenSent(t, w, write.holds)
					run := grant.ask(t, w, fileIssueInput(newIssueWords, &apiMoveGoing.GoingContextInputForTest{Project: apitest.CommandWitnessProject}))
					testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, newIssueWriter)
					testwait.Receive(t, "the "+write.name+"'s write to reach its route", held)
					apitest.AwaitLockWaiters(t, w.Db, 1)
					if ends {
						grant.end(t, w, run)
					}
					let()
					var state string
					testwait.Until(t, "the run to end", func() (string, bool) {
						if err := w.Db.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1::uuid`, run).Scan(&state); err != nil {
							t.Fatal(err)
						}
						return state, goingrun.Ended(state)
					})
					filed := filedCount(t, w, newIssueTitle)
					route := ""
					if filed == 1 {
						route = w.RouteOf(t, w.Filed(t, newIssueTitle).Key)
					}
					t.Logf("the run ended %s; its writes answered %v; it filed %d issues, routed %q", state, written(), filed, route)
					if !ends {
						if want := "session:" + session; state != "done" || filed != 1 || route != want {
							t.Fatalf("control: with the %s standing the run ended %s, filed %d issues and routed %q; want done, one and %q", grant.name, state, filed, route, want)
						}
						return
					}
					requireNoHandlerFailure(t, "after the "+grant.name+" ended behind the lock of the "+write.name, logged)
					if wantFiled := map[string]int{"create": 0, "route": 1}[write.name]; filed != wantFiled || route != "" || !slices.Contains(written(), planChanged) {
						t.Fatalf("after the %s ended behind the lock of the %s the run filed %d issues, routed %q, and the writes answered %v; want %d, no route and %s",
							grant.name, write.name, filed, route, written(), wantFiled, planChanged)
					}
				})
			}
		}
	}
}

func TestAWriteOfTheBarThatHandsOverNoCheckAtCommitIsRefused(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	key, path := approvedRename(t, w)
	_, listener := testserver.AgentOf(w.Server, t.Context())
	alice := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredential, Proven: true}
	caller := apiMoveGoing.GoingBarCaller(alice, true, runIDOf(path))
	call := goingplan.Call{Method: http.MethodPatch, Path: "/api/v2/issues/" + key, Body: []byte(`{"title":"` + renamedTitle + `"}`)}
	answer, _, _ := apiMoveGoing.ServeGoingWriteForTest(listener.S, t.Context(), caller, call, nil, nil)
	if title := w.IssueTitle(t, key); answer.Status != http.StatusInternalServerError || title != heldTitle {
		t.Fatalf("a write that hands over no check answered %d %s and left %s titled %q; want 500 and %q", answer.Status, answer.Body, key, title, heldTitle)
	}
	answer, _, _ = apiMoveGoing.ServeGoingWriteForTest(listener.S, t.Context(), caller, call, nil, func(context.Context, pgx.Tx) error { return nil })
	if title := w.IssueTitle(t, key); answer.Status != http.StatusOK || title != renamedTitle {
		t.Fatalf("control: the same write with a check that passes answered %d %s and left %s titled %q; want 200 and %q", answer.Status, answer.Body, key, title, renamedTitle)
	}
}

func TestAWriteOfTheBarThatActsOutsideTheDatabaseWithoutItsMarkIsRefused(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
		options.AgentStream = stream
	})
	interrupts := "/api/v2" + apitest.InterruptTestPath
	path, _ := w.Propose(t, "interrupt the agent", apitest.CommandCall(t, http.MethodPost, interrupts, map[string]any{"turn_id": "turn"}))
	_, listener := testserver.AgentOf(w.Server, t.Context())
	alice := model.Actor{Kind: "user", ID: apitest.CommandWitnessAlice, Credential: core.PersonCredential, Proven: true}
	caller := apiMoveGoing.GoingBarCaller(alice, true, runIDOf(path))
	call := goingplan.Call{Method: http.MethodPost, Path: interrupts, Body: []byte(`{"turn_id":"turn"}`)}
	passes := func(context.Context, pgx.Tx) error { return nil }
	answer, _, _ := apiMoveGoing.ServeGoingWriteForTest(listener.S, t.Context(), caller, call, nil, passes)
	if sent := len(stream.Interrupts(apitest.InterruptTestSession)); answer.Status != http.StatusInternalServerError || sent != 0 {
		t.Fatalf("an interrupt the bar sent with no mark of its row answered %d %s and sent the agent %d stops; want 500 and none", answer.Status, answer.Body, sent)
	}
	marked := goingkit.WithGoingOutsideAct(t.Context(), passes, new(atomic.Bool))
	answer, _, _ = apiMoveGoing.ServeGoingWriteForTest(listener.S, marked, caller, call, nil, passes)
	if sent := len(stream.Interrupts(apitest.InterruptTestSession)); answer.Status != http.StatusOK || sent != 1 {
		t.Fatalf("control: the same interrupt with the mark of its row answered %d %s and sent the agent %d stops; want 200 and one", answer.Status, answer.Body, sent)
	}
}
