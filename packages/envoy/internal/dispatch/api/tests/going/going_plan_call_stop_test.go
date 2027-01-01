//go:build testhooks

package going_test

import (
	"context"
	"net/http"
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
	path, client := w.Propose(t, "interrupt the agent", apitest.CommandCall(t, http.MethodPost, interrupts, turn))
	callStoppedBeforeItsRoute(t, w, path, client)
	if after, row := len(stream.Interrupts(apitest.InterruptTestSession)), w.ReadPlan(t, path).Rows[0]; after != sent || row.State == "done" {
		t.Fatalf("the interrupt stopped before its route sent the agent %d stops (before %d) and reads its row %s (%q), want no stop sent and the row not done",
			after, sent, row.State, row.Reason)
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
