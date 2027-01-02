//go:build testhooks

package going_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func TestACommandBarBroadcastIsOneRowThatSendsOneBroadcast(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.NewBroadcastListener(t, apitest.BroadcastSessions)
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	const words = "Stand down and report status."
	broadcasts := func() int {
		t.Helper()
		var count int
		if err := w.Db.Pool.QueryRow(t.Context(), `select count(*) from broadcasts where body = $1`, words).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	operation, offered := api.ServerGoingAPIForTest(w.Server).Named("POST /api/v2/broadcasts")
	if !offered || operation.Waits() == "" || operation.Undo.Made() {
		t.Fatalf("the catalogue offers the broadcast %t, waits %q, undo %t; want offered, waiting for the person, with no Undo",
			offered, operation.Waits(), operation.Undo.Made())
	}

	path, client := w.Propose(t, "Tell the planner and the tester to stand down",
		apitest.CommandCall(t, http.MethodPost, "/api/v2/broadcasts", map[string]any{
			"body": words, "delivery": "steer", "session_ids": []string{"planner", "tester"},
		}))
	plan := w.ReadPlan(t, path)
	if len(plan.Rows) != 1 || plan.Rows[0].Class != "call" || plan.Rows[0].Tool != agentwire.ToolDispatch {
		t.Fatalf("the plan holds %+v, want one call row for both sessions", plan.Rows)
	}
	if plan.Rows[0].Undoable {
		t.Fatalf("the broadcast's row says Undo reverses it, and its route declares no Undo: %+v", plan.Rows[0])
	}
	if made := broadcasts(); made != 0 {
		t.Fatalf("the plan sent %d broadcasts before the person approved it", made)
	}
	apitest.RequireCommandStatus(t, "approve the broadcast", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	carry := func(step int) agentwire.CallAnswer {
		t.Helper()
		answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		if err != nil {
			t.Fatalf("carry out the broadcast at step %d: %v", step, err)
		}
		return answer
	}
	if answer := carry(step); answer.Status != http.StatusCreated {
		t.Fatalf("the approved broadcast answered %d %s, want 201", answer.Status, answer.Body)
	}
	landings, err := goingplan.Landings(t.Context(), w.Db.Pool, plan.Run)
	if err != nil || len(landings) != 1 || landings[0].Effect == nil || landings[0].Effect.Item == "" {
		t.Fatalf("the broadcast kept %+v (%v), want one landing that names the broadcast", landings, err)
	}
	for _, statement := range []string{
		`delete from going_plan_landings where run_id = $1::uuid`,
		`update going_plan_rows set state = 'approved' where run_id = $1::uuid`,
		`update going_plans set state = 'approved' where run_id = $1::uuid`,
	} {
		apitest.SeedExec(t, w.Db, "put the run as a crash would leave it", statement, plan.Run)
	}
	if answer := carry(step + 1); answer.Status != http.StatusCreated {
		t.Fatalf("the broadcast sent again after its landing was lost answered %d %s", answer.Status, answer.Body)
	}
	if made := broadcasts(); made != 1 {
		t.Fatalf("the one approved row made %d broadcasts, want one", made)
	}
	testserver.RelayBesideOnce(t, w.Db)
	delivered := testserver.AwaitBroadcastDeliveries(t, w.Alice, landings[0].Effect.Item)
	if got := apitest.SendTargets(delivered); !apitest.EqualStrings(got, []string{"planner", "tester"}) {
		t.Fatalf("the broadcast reached %v, want the planner and the tester", got)
	}
	if got := sends.Targets(); !apitest.EqualStrings(got, []string{"planner", "tester"}) {
		t.Fatalf("the listener was sent %v, want one message to each recipient", got)
	}

	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	for _, attempt := range []string{"first", "second"} {
		res := apitest.ReverseCommand(w.Alice, path)
		apitest.RequireCommandStatus(t, attempt+" Undo of the run", res, http.StatusOK)
		outcome := apitest.DecodeBody[goingplan.Undo](t, res)
		if len(outcome.Lines) != 1 || outcome.Lines[0].Row != 0 || len(outcome.Lines[0].Fields) == 0 {
			t.Fatalf("the %s Undo answered %s, want the broadcast's row listed", attempt, res.Body)
		}
		for _, field := range outcome.Lines[0].Fields {
			if field.OK || field.Message != apiMoveGoing.GoingSentNotUndoneWordsForTest {
				t.Fatalf("the %s Undo lists %+v, want it sent and not undone", attempt, field)
			}
		}
	}
	if made := broadcasts(); made != 1 {
		t.Fatalf("after Undo there are %d broadcasts, want the one sent", made)
	}
	if run := readCommandRun(t, w, path); run.Undoable {
		t.Fatalf("after Undo the run still offers Undo")
	}
}
