//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const commandCallWords = "Comment on the issue"

type heldWrite struct {
	release func()
	answer  chan error
}

func holdAfterTheWrite(t *testing.T, c testserver.CommandCallRun) heldWrite {
	t.Helper()
	written, release, once := make(chan struct{}), make(chan struct{}), new(sync.Once)
	held := heldWrite{release: func() { once.Do(func() { close(release) }) }, answer: make(chan error, 1)}
	t.Cleanup(held.release)
	canonical, calls := testserver.GoingWritesOf(c.W.Server).Handler(), new(atomic.Int32)
	holding := http.NewServeMux()
	holding.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
		first := calls.Add(1) == 1
		canonical.ServeHTTP(rw, r)
		if first {
			close(written)
			<-release
		}
	})
	testserver.GoingWritesOf(c.W.Server).Put(holding)
	row := c.Run.Rows[0]
	go func() {
		_, err := c.Client.Call(context.WithoutCancel(t.Context()), agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
			Step: c.Step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		held.answer <- err
	}()
	select {
	case <-written:
	case err := <-held.answer:
		t.Fatalf("the call answered before its route wrote anything: %v", err)
	case <-t.Context().Done():
		t.Fatal("the call's route never wrote")
	}
	return held
}

func (h heldWrite) letGo(t *testing.T) {
	t.Helper()
	h.release()
	t.Logf("the held call answered once let go, error %v", <-h.answer)
}

func continueCommandRun(t *testing.T, w testserver.CommandWitness, earlier string) (string, goingplan.Plan) {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: commandCallWords, Continues: earlier}, "")
	apitest.RequireCommandStatus(t, "Continue", res, http.StatusCreated)
	path := apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, res).ID
	w.PlannerCarriesOut(t, time.Hour)
	plan := w.ReadPlan(t, path)
	if plan.State != "waiting" || len(plan.Rows) != 1 {
		t.Fatalf("the Continue's plan is %s with %d rows, want the one carried row waiting for its person", plan.State, len(plan.Rows))
	}
	return path, plan
}

func approveAndCarryOut(t *testing.T, w testserver.CommandWitness, path string, plan goingplan.Plan) {
	t.Helper()
	apitest.RequireCommandStatus(t, "approve the carried row", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	w.PlannerCarriesOut(t, time.Hour)
}

func requireCarriedCallLanded(t *testing.T, c testserver.CommandCallRun, words, path string, carried goingplan.Plan) {
	t.Helper()
	if made := c.Comments(t, words); made != 1 {
		t.Fatalf("the earlier run's write and the Continue made %d comments, want the one the earlier run wrote", made)
	}
	if plan := c.W.ReadPlan(t, path); plan.Rows[0].State != "done" {
		t.Fatalf("the Continue's row reads %s (%q), want it done by the earlier write", plan.Rows[0].State, plan.Rows[0].Reason)
	}
	if !carried.Rows[0].OutcomeUnknown {
		t.Fatal("the Continue carried a row whose call was sent as one that did not run, want its outcome unknown")
	}
}

func TestAContinueWhileACallIsStillWritingDoesNotWriteItsChangeAgain(t *testing.T) {
	t.Parallel()
	const words = "The ferry sails at noon."
	c := startCommandCall(t, words)
	held := holdAfterTheWrite(t, c)
	c.W.Stop(t, c.Path)
	path, carried := continueCommandRun(t, c.W, c.Id)
	held.letGo(t)
	approveAndCarryOut(t, c.W, path, carried)
	requireCarriedCallLanded(t, c, words, path, carried)
}

func TestAContinueAfterTheServerEndedBetweenAWriteAndItsResultDoesNotWriteItsChangeAgain(t *testing.T) {
	t.Parallel()
	const words = "The ferry sails at one."
	c := startCommandCall(t, words)
	if answer := c.CarryOut(t, c.Step); answer.Status != http.StatusCreated {
		t.Fatalf("the approved call answered %d %s", answer.Status, answer.Body)
	}
	c.LoseLanding(t, "approved")
	if _, err := c.W.Db.Pool.Exec(t.Context(), `update request_keys set status = null, headers = null, response = null,
		leased_at = now() - interval '1 day' where idempotency_key like 'going.' || $1 || '.%'`, c.Id); err != nil {
		t.Fatalf("lose the route's stored answer as a crash would: %v", err)
	}
	c.W.Stop(t, c.Path)
	path, carried := continueCommandRun(t, c.W, c.Id)
	approveAndCarryOut(t, c.W, path, carried)
	requireCarriedCallLanded(t, c, words, path, carried)
}

func TestAContinueOfAContinueWhileACallIsStillWritingDoesNotWriteItsChangeAgain(t *testing.T) {
	t.Parallel()
	const words = "The ferry sails at two."
	c := startCommandCall(t, words)
	held := holdAfterTheWrite(t, c)
	c.W.Stop(t, c.Path)
	second, plan := continueCommandRun(t, c.W, c.Id)
	apitest.RequireCommandStatus(t, "approve the carried row", c.W.Review(t, second, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	c.W.Stop(t, second)
	held.letGo(t)
	third, carried := continueCommandRun(t, c.W, apitest.RunIDOf(second))
	approveAndCarryOut(t, c.W, third, carried)
	requireCarriedCallLanded(t, c, words, third, carried)
}

func TestAContinuePastARefusalWhoseCauseWentAwayWritesItsChange(t *testing.T) {
	t.Parallel()
	const words = "Give the new opening time."
	w := testserver.NewCommandWitness(t)
	f := testserver.SeedCommandDocument(t, w)
	path, client := w.Propose(t, commandCallWords, apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+f.Issue+"/comments", map[string]any{
		"body":       words,
		"anchor":     map[string]string{"artifact": f.Artifact, "quote": "North gate opens at eight."},
		"suggestion": map[string]string{"replace_with": "North gate opens at nine."},
	}))
	apitest.RequireCommandStatus(t, "approve the suggestion", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	id := apitest.RunIDOf(path)
	run, step := apitest.ClaimCommandRows(t, client, id, []int{0})
	c := testserver.CommandCallRun{W: w, Issue: f.Issue, Id: id, Path: path, Client: client, Run: run, Step: step}
	status := func(doing, status string) {
		apitest.RequireCommandStatus(t, doing, apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v2/issues/"+f.Issue,
			map[string]any{"status": status}, ""), http.StatusOK)
	}
	canonical, calls := testserver.GoingWritesOf(w.Server).Handler(), new(atomic.Int32)
	closing := http.NewServeMux()
	closing.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
		first := calls.Add(1) == 1
		if first {
			status("close the issue under the suggestion", "done")
		}
		canonical.ServeHTTP(rw, r)
		if first {
			w.Stop(t, path)
		}
	})
	testserver.GoingWritesOf(w.Server).Put(closing)
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	t.Logf("the call refused while the run stopped answered %d %s, error %v", answer.Status, answer.Body, err)
	if made := c.Comments(t, words); made != 0 {
		t.Fatalf("control: the route wrote %d suggestions on the closed issue, want its refusal", made)
	}
	status("open the issue again", "todo")
	next, carried := continueCommandRun(t, w, id)
	approveAndCarryOut(t, w, next, carried)
	if plan := w.ReadPlan(t, next); plan.Rows[0].State != "done" || c.Comments(t, words) != 1 {
		t.Fatalf("the Continue's row reads %s (%q) with %d suggestions made, want it done with the one suggestion", plan.Rows[0].State, plan.Rows[0].Reason, c.Comments(t, words))
	}
}

func TestAStopDuringACallsWriteKeepsWhatTheWriteMadeAndItsUndo(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"before_the_write", "after_the_write"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			const words = "The ferry waits for the storm to pass."
			c := startCommandCall(t, words)
			canonical, stops := testserver.GoingWritesOf(c.W.Server).Handler(), new(atomic.Int32)
			stopping := http.NewServeMux()
			stopping.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
				first := stops.Add(1) == 1
				if first && when == "before_the_write" {
					c.W.Stop(t, c.Path)
				}
				canonical.ServeHTTP(rw, r)
				if first && when == "after_the_write" {
					c.W.Stop(t, c.Path)
				}
			})
			testserver.GoingWritesOf(c.W.Server).Put(stopping)
			row := c.Run.Rows[0]
			answer, err := c.Client.Call(t.Context(), agentwire.CallRequest{Run: c.Run.ID, LeaseToken: c.Run.LeaseToken,
				Step: c.Step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			t.Logf("the call stopped %s answered %d %s, error %v", when, answer.Status, answer.Body, err)
			if stops.Load() == 0 {
				t.Fatal("control: the call reached no write route, so the run was never stopped during its write")
			}
			if when == "before_the_write" {
				landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
				if made := c.Comments(t, words); made != 0 || err != nil || len(landings) != 0 {
					t.Fatalf("the call stopped before its write made %d comments and kept %+v (%v), want none: the run stopped at once", made, landings, err)
				}
				res := apitest.DispatchRequest(t, c.W.Alice, http.MethodGet, c.Path, nil, "")
				apitest.RequireCommandStatus(t, "read the stopped run", res, http.StatusOK)
				run, row := apitest.DecodeBody[apiMoveGoing.GoingRunWithPlanForTest](t, res), c.W.ReadPlan(t, c.Path).Rows[0]
				if run.Undoable || row.State == "done" || row.OutcomeUnknown {
					t.Fatalf("the run stopped before its write offers Undo %t and reads its row %s (outcome unknown %t, %q), want no Undo and the row left for Continue as not made",
						run.Undoable, row.State, row.OutcomeUnknown, row.Reason)
				}
				path, carried := continueCommandRun(t, c.W, c.Id)
				if carried.Rows[0].OutcomeUnknown {
					t.Fatal("the Continue carried the refused row as one whose change may have been made, want it as not made")
				}
				approveAndCarryOut(t, c.W, path, carried)
				if made, row := c.Comments(t, words), c.W.ReadPlan(t, path).Rows[0]; made != 1 || row.State != "done" {
					t.Fatalf("the Continue of the refused row made %d comments and reads it %s (%q), want one comment and the row done", made, row.State, row.Reason)
				}
				var stopped, continued int
				if err := c.W.Db.Pool.QueryRow(t.Context(), `select
					(select tries from going_plan_rows where run_id = $1::uuid and row = 0),
					(select tries from going_plan_rows where run_id = $2::uuid and row = 0)`, c.Id, apitest.RunIDOf(path)).Scan(&stopped, &continued); err != nil {
					t.Fatal(err)
				}
				if stopped != 1 || continued != 1 {
					t.Fatalf("the stopped run's row counts %d tries and the Continue's %d, want the refused send counted on the stopped run alone: 1 and 1", stopped, continued)
				}
				return
			}
			if made := c.Comments(t, words); made != 1 {
				t.Fatalf("the call stopped %s made %d comments, want the one it wrote", when, made)
			}
			landings, err := goingplan.Landings(t.Context(), c.W.Db.Pool, c.Id)
			if err != nil || len(landings) != 1 || landings[0].Effect == nil || landings[0].Effect.Undo == nil {
				t.Fatalf("the run stopped %s kept %+v (%v), want the landing of the comment it made with its Undo", when, landings, err)
			}
			plan := c.W.ReadPlan(t, c.Path)
			if row := plan.Rows[0]; row.State != "done" {
				t.Fatalf("the run stopped %s reads its row %s (%q), want it done: the comment stands", when, row.State, row.Reason)
			}
			c.W.RequireRunOffersUndo(t, c.Path)
			res := apitest.ReverseCommand(c.W.Alice, c.Path)
			apitest.RequireCommandStatus(t, "Undo the stopped run", res, http.StatusOK)
			outcome := apitest.DecodeBody[goingplan.Undo](t, res)
			if len(outcome.Lines) != 1 || len(outcome.Lines[0].Fields) == 0 || !outcome.Lines[0].Fields[0].OK ||
				!goingplan.BesideReceipt(outcome.Lines[0].Fields, 1) {
				t.Fatalf("the Undo of the stopped run answered %s, want the comment's line reversed and only named leftovers after it", res.Body)
			}
			var deleted bool
			if err := c.W.Db.Pool.QueryRow(t.Context(), `select deleted_at is not null from comments where id = $1::uuid`,
				landings[0].Effect.Item).Scan(&deleted); err != nil || !deleted {
				t.Fatalf("the Undo of the stopped run left the comment in place (deleted %t, %v)", deleted, err)
			}
		})
	}
}

func TestAStopBeforeAnArchitectureSyncLeavesTheSourceUnsynced(t *testing.T) {
	t.Parallel()
	fake := apitest.TwoSourceFake()
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
		app := testserver.ArchitectureAppOptions(t, fake)
		options.App, options.GithubAPIBase = app.App, app.GithubAPIBase
	})
	project := apitest.CommandWitnessProject
	apitest.CreateTestProject(t, w.Alice, project)
	apitest.RequireCommandStatus(t, "save the architecture source", apitest.DispatchRequest(t, w.Alice, http.MethodPut,
		"/api/v2/projects/"+project+"/architecture-sources/legion/arch", map[string]string{"branch": "main"}, ""), http.StatusOK)
	synced := func() string {
		t.Helper()
		var at string
		if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(last_sync_at::text, '') || ' ' || coalesce(last_commit, '')
			from architecture_sources where project_key = $1 and repo = 'legion/arch'`, project).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	before := synced()
	fake.Repos["legion/arch"].Commit = apitest.ShaOne
	path, client := w.Propose(t, "sync the architecture of "+project, apitest.CommandCall(t, http.MethodPost,
		"/api/v2/projects/"+project+"/architecture-syncs", map[string]any{"repos": []string{"legion/arch"}}))
	callStoppedBeforeItsRoute(t, w, path, client)
	if after, row := synced(), w.ReadPlan(t, path).Rows[0]; after != before || row.State == "done" {
		t.Fatalf("the sync stopped before its route left the source at %q (before %q) and reads its row %s (%q), want the source unsynced and the row not done",
			after, before, row.State, row.Reason)
	}
}

func TestAStopBeforeAnInterruptOfAnAgentSendsItNoStop(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
		options.AgentStream = stream
	})
	interrupts, turn := "/api/v2"+apitest.InterruptTestPath, map[string]any{"turn_id": "turn"}
	apitest.RequireCommandStatus(t, "interrupt the agent at once", apitest.DispatchRequest(t, w.Alice, http.MethodPost, interrupts, turn, ""), http.StatusOK)
	sent := len(stream.Interrupts(apitest.InterruptTestSession))
	if sent != 1 {
		t.Fatalf("control: an interrupt of the agent sent it %d stops, want one", sent)
	}
	path, client := w.Propose(t, commandCallWords, apitest.CommandCall(t, http.MethodPost, interrupts, turn))
	callStoppedBeforeItsRoute(t, w, path, client)
	if after, row := len(stream.Interrupts(apitest.InterruptTestSession)), w.ReadPlan(t, path).Rows[0]; after != sent || row.State != "approved" {
		t.Fatalf("the interrupt stopped before its route sent the agent %d stops (before %d) and reads its row %s (%q), want no stop sent and the row approved, not made",
			after, sent, row.State, row.Reason)
	}
	next, carried := continueCommandRun(t, w, apitest.RunIDOf(path))
	approveAndCarryOut(t, w, next, carried)
	if after, row := len(stream.Interrupts(apitest.InterruptTestSession)), w.ReadPlan(t, next).Rows[0]; after != sent+1 || row.State != "done" || carried.Rows[0].OutcomeUnknown {
		t.Fatalf("the Continue of the interrupt stopped before its route sent the agent %d stops (before %d), carried it as possibly made %t and reads it %s (%q), want one stop, the row carried as not made and done",
			after, sent, carried.Rows[0].OutcomeUnknown, row.State, row.Reason)
	}
}

func TestAnInterruptOfTheBarThatWentOutReadsDoneOrPossiblyDoneAndIsNotSentAgain(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"no_stop", "a_stop_after_it_went_out"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			var sent atomic.Int32
			w, path, call := proposeInterruptAndComment(t, func(w testserver.CommandWitness, path, message string) agentstream.Frame {
				sent.Add(1)
				if when == "a_stop_after_it_went_out" {
					w.Stop(t, path)
				}
				return agentstream.Frame(`{"v":1,"outcome":"stopped","withdrawn":["` + message + `"]}`)
			})
			answer, err := call(1)
			t.Logf("the interrupt with %s answered %d %s, error %v", when, answer.Status, answer.Body, err)
			if when == "no_stop" {
				if row := w.ReadPlan(t, path).Rows[0]; sent.Load() != 1 || row.State != "done" {
					t.Fatalf("the interrupt sent the agent %d stops and reads its row %s (%q), want one stop and the row done: its withdrawal commits while the row reads possibly made",
						sent.Load(), row.State, row.Reason)
				}
				if _, err := w.Db.Pool.Exec(t.Context(), `with lost as (delete from going_plan_landings where run_id = $1::uuid and row = 0)
					update going_plan_rows set state = 'unknown' where run_id = $1::uuid and row = 0`, apitest.RunIDOf(path)); err != nil {
					t.Fatalf("put the row as a crash between its stop and its result would leave it: %v", err)
				}
				answer, err = call(2)
				t.Logf("the same row called again answered %d %s, error %v", answer.Status, answer.Body, err)
				if row := w.ReadPlan(t, path).Rows[0]; sent.Load() != 1 || row.State != "unknown" || row.Reason != apiMoveGoing.GoingRowUnknownWordsForTest {
					t.Fatalf("the row called again after a crash between its stop and its result sent the agent %d stops and reads it %s (%q), want no other stop and the row possibly made",
						sent.Load(), row.State, row.Reason)
				}
				return
			}
			if row := w.ReadPlan(t, path).Rows[0]; sent.Load() != 1 || row.State != "unknown" || row.Reason != apiMoveGoing.GoingRowBegunWordsForTest {
				t.Fatalf("the interrupt stopped after it went out sent the agent %d stops and reads its row %s (%q), want one stop and the row possibly made, in the words of a change cut off",
					sent.Load(), row.State, row.Reason)
			}
			res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
				apiMoveGoing.GoingRunInputForTest{Words: commandCallWords, Continues: apitest.RunIDOf(path)}, "")
			apitest.RequireCommandStatus(t, "Continue", res, http.StatusCreated)
			next := apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, res).ID
			w.PlannerCarriesOut(t, time.Hour)
			if carried := w.ReadPlan(t, next); sent.Load() != 1 || carried.State != "waiting" || len(carried.Rows) != 2 || !carried.Rows[0].OutcomeUnknown {
				t.Fatalf("the Continue sent the agent %d stops and carried a %s plan of %+v, want no other stop and the interrupt carried first as possibly made, for its person to approve",
					sent.Load(), carried.State, carried.Rows)
			}
		})
	}
}

func TestAnInterruptReadsPossiblyMadeFromBeforeItGoesOutAndAContinueCarriesItSo(t *testing.T) {
	t.Parallel()
	var sent atomic.Int32
	out, release := make(chan struct{}), make(chan struct{})
	w, path, call := proposeInterruptAndComment(t, func(testserver.CommandWitness, string, string) agentstream.Frame {
		if sent.Add(1) == 1 {
			close(out)
			<-release
		}
		return agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`)
	})
	answered, let := make(chan struct{}), sync.OnceFunc(func() { close(release) })
	t.Cleanup(func() {
		let()
		<-answered
	})
	go func() {
		defer close(answered)
		answer, err := call(1)
		t.Logf("the interrupt held at the agent answered %d %s, error %v", answer.Status, answer.Body, err)
	}()
	select {
	case <-out:
	case <-answered:
		t.Fatal("the interrupt answered before its stop went out")
	}
	landings, read := goingplan.Landings(t.Context(), w.Db.Pool, apitest.RunIDOf(path))
	if row := w.ReadPlan(t, path).Rows[0]; row.State != "unknown" || read != nil || len(landings) != 0 {
		t.Fatalf("the interrupt out at the agent reads its row %s (%q) and keeps %+v (%v), want the row possibly made and no landing yet, as a server that ends now would leave it",
			row.State, row.Reason, landings, read)
	}
	w.Stop(t, path)
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns,
		apiMoveGoing.GoingRunInputForTest{Words: commandCallWords, Continues: apitest.RunIDOf(path)}, "")
	apitest.RequireCommandStatus(t, "Continue", res, http.StatusCreated)
	next := apitest.CommandBarRuns + "/" + apitest.DecodeBody[struct{ ID string }](t, res).ID
	w.PlannerCarriesOut(t, time.Hour)
	let()
	<-answered
	if carried := w.ReadPlan(t, next); sent.Load() != 1 || len(carried.Rows) != 2 || !carried.Rows[0].OutcomeUnknown {
		t.Fatalf("the Continue of the run stopped while its interrupt was out sent the agent %d stops and carried %+v, want one stop and the interrupt carried first as possibly made",
			sent.Load(), carried.Rows)
	}
}

func TestAStopWhileTheFirstOfTwoArchitectureSourcesImportsLeavesTheSecondUnsyncedAndTheRowPossiblyMade(t *testing.T) {
	t.Parallel()
	for arm, body := range map[string]map[string]any{"named_sources": {"repos": []string{"legion/arch", "acme/infra"}}, "every_source": {}} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			fake := apitest.TwoSourceFake()
			var w testserver.CommandWitness
			var path string
			var armed atomic.Bool
			first := make(chan string, 1)
			w = testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
				options.App = testserver.ArchitectureAppOptions(t, fake).App
				options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: fake.Handler(t).ServeHTTP, Record: func(r *http.Request) {
					if strings.Contains(r.URL.Path, "/commits/") && armed.CompareAndSwap(true, false) {
						w.Stop(t, path)
						first <- strings.Join(strings.Split(r.URL.Path, "/")[2:4], "/")
					}
				}})
			})
			project := apitest.CommandWitnessProject
			apitest.CreateTestProject(t, w.Alice, project)
			synced := map[string]func() string{}
			before := map[string]string{}
			for _, repo := range []string{"legion/arch", "acme/infra"} {
				apitest.RequireCommandStatus(t, "save the architecture source "+repo, apitest.DispatchRequest(t, w.Alice, http.MethodPut,
					"/api/v2/projects/"+project+"/architecture-sources/"+repo, map[string]string{"branch": "main"}, ""), http.StatusOK)
				synced[repo] = func() string {
					t.Helper()
					var at string
					if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(last_sync_at::text, '') || ' ' || coalesce(last_commit, '')
						from architecture_sources where project_key = $1 and repo = $2`, project, repo).Scan(&at); err != nil {
						t.Fatal(err)
					}
					return at
				}
				before[repo] = synced[repo]()
			}
			fake.Repos["legion/arch"].Commit, fake.Repos["acme/infra"].Commit = apitest.ShaOne, apitest.ShaTwo
			var client agentwire.Client
			path, client = w.Propose(t, "sync the architecture of "+project, apitest.CommandCall(t, http.MethodPost,
				"/api/v2/projects/"+project+"/architecture-syncs", body))
			apitest.RequireCommandStatus(t, "approve the sync", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
			run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0})
			row := run.Rows[0]
			armed.Store(true)
			answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
				Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
			t.Logf("the sync stopped while it imported answered %d %s, error %v", answer.Status, answer.Body, err)
			var stoppedIn string
			select {
			case stoppedIn = <-first:
			default:
				t.Fatal("control: the sync read the head of no source, so the run was never stopped while it imported")
			}
			second := "acme/infra"
			if stoppedIn == second {
				second = "legion/arch"
			}
			t.Logf("%s, stopped while it imported, reads %q after the sync and %q before", stoppedIn, synced[stoppedIn](), before[stoppedIn])
			if after, kept := synced[second](), w.ReadPlan(t, path).Rows[0]; after != before[second] || kept.State != "unknown" || kept.Reason != apiMoveGoing.GoingRowBegunWordsForTest {
				t.Fatalf("the sync stopped while it imported %s left %s at %q (before %q) and reads its row %s (%q), want %s not imported and the row possibly made, in the words of a change cut off",
					stoppedIn, second, after, before[second], kept.State, kept.Reason, second)
			}
		})
	}
}

func TestAnOutsideWriteThatItsRouteRefusesBeforeItActsReadsNotMade(t *testing.T) {
	t.Parallel()
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
		app := testserver.ArchitectureAppOptions(t, apitest.TwoSourceFake())
		options.App, options.GithubAPIBase = app.App, app.GithubAPIBase
	})
	project := apitest.CommandWitnessProject
	apitest.CreateTestProject(t, w.Alice, project)
	path, client := w.Propose(t, "sync the architecture of "+project, apitest.CommandCall(t, http.MethodPost,
		"/api/v2/projects/"+project+"/architecture-syncs", map[string]any{"repos": []string{"legion/arch"}}))
	apitest.RequireCommandStatus(t, "approve the sync", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0})
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	t.Logf("the sync of a source the project does not hold answered %d %s, error %v", answer.Status, answer.Body, err)
	if kept := w.ReadPlan(t, path).Rows[0]; kept.State != "failed" || kept.OutcomeUnknown {
		t.Fatalf("the sync of a source the project does not hold reads its row %s (%q, outcome unknown %t), want it failed as not made: its route refused it before it imported anything",
			kept.State, kept.Reason, kept.OutcomeUnknown)
	}
}

func proposeInterruptAndComment(t *testing.T, answer func(w testserver.CommandWitness, path, message string) agentstream.Frame) (testserver.CommandWitness, string, func(call int) (agentwire.CallAnswer, error)) {
	t.Helper()
	var w testserver.CommandWitness
	var path, message string
	source := apitest.InterruptSource{Source: agentstream.NewMemory(), Answer: func(_, _ context.Context, _, _ string) (agentstream.Frame, error) {
		return answer(w, path, message), nil
	}}
	listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{apitest.InterruptTestSession: {Title: "stop target", Capabilities: []string{"steer"}}})
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, EnvoyURL: listener.Url})
	w = testserver.HeaderCommandWitness(handler, database, served, t.Context())
	message = testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession).ID
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	var client agentwire.Client
	path, client = w.Propose(t, commandCallWords,
		apitest.CommandCall(t, http.MethodPost, "/api/v2"+apitest.InterruptTestPath, map[string]any{"turn_id": "turn"}),
		apitest.CommandCall(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": "The ferry waits."}))
	apitest.RequireCommandStatus(t, "approve both rows", w.Review(t, path, w.ReadPlan(t, path),
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0, 1})
	row := run.Rows[0]
	return w, path, func(call int) (agentwire.CallAnswer, error) {
		return client.Call(context.WithoutCancel(t.Context()), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: call, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	}
}

func callStoppedBeforeItsRoute(t *testing.T, w testserver.CommandWitness, path string, client agentwire.Client) {
	t.Helper()
	apitest.RequireCommandStatus(t, "approve the call", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, apitest.RunIDOf(path), []int{0})
	canonical, stops := testserver.GoingWritesOf(w.Server).Handler(), new(atomic.Int32)
	stopping := http.NewServeMux()
	stopping.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
		if stops.Add(1) == 1 {
			w.Stop(t, path)
		}
		canonical.ServeHTTP(rw, r)
	})
	testserver.GoingWritesOf(w.Server).Put(stopping)
	row := run.Rows[0]
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	t.Logf("the call stopped before its route answered %d %s, error %v", answer.Status, answer.Body, err)
	if stops.Load() == 0 {
		t.Fatal("control: the call reached no write route, so the run was never stopped before it")
	}
}
