//go:build testhooks

package going_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newHeaderCommandWitness(t *testing.T) testserver.CommandWitness {
	t.Helper()
	return testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{})
}

func TestSignedInCommandApprovalAndUndo(t *testing.T) {
	t.Parallel()
	t.Run("ordered_split_with_selective_approval_and_real_reversal", func(t *testing.T) {
		logged, logger := apitest.ServerLog()
		w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) { options.Logger = logger })
		parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
		first := w.NewChild(t, "Dock timetable", parent)
		second := w.NewChild(t, "Crew rota", parent)
		omitted := w.NewChild(t, "Maintenance schedule", parent)
		before := w.Issues(t)
		create := func(title string) agentwire.PlanChange {
			return apitest.CommandCall(t, http.MethodPost, "/api/v2/issues", map[string]any{
				"project": apitest.CommandWitnessProject, "parent": parent, "title": title,
			})
		}
		move := func(issue string, slot int) agentwire.PlanChange {
			change := apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"parent": fmt.Sprintf("$%d", slot)})
			change.Needs = []int{slot}
			return change
		}
		path, client := w.Propose(t, "Split the ferry work and update the schedule title",
			create("Dock work"), move(first, 0), create("Crew work"), move(second, 2),
			create("Maintenance work"), move(omitted, 4), apitest.E4Rename(t, first, "Published timetable"))
		plan := w.ReadPlan(t, path)
		if plan.State != "waiting" || len(plan.Rows) != 7 || !slices.Equal(plan.Rows[1].Needs, []int{0}) ||
			!slices.Equal(plan.Rows[3].Needs, []int{2}) || !slices.Equal(plan.Rows[5].Needs, []int{4}) {
			t.Fatalf("the plan did not show the three ordered create/move pairs: %+v", plan)
		}
		w.Unchanged(t, before)

		res := w.Review(t, path, plan,
			apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true},
			apitest.CommandTick{Row: 2, Tick: true}, apitest.CommandTick{Row: 3, Tick: true},
			apitest.CommandTick{Row: 4, Tick: false}, apitest.CommandTick{Row: 5, Tick: true},
			apitest.CommandTick{Row: 6, Tick: true, Values: map[string]string{"title": "Reviewed timetable"}})
		apitest.RequireCommandStatus(t, "approve selected rows via PUT /api/v2/going-runs/{id}/plan-review", res, http.StatusOK)
		apitest.ApplyCommandRows(t, client, plan.Run, []int{0, 1, 2, 3, 6},
			agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: 4},
				Tool: agentwire.ToolDispatch, Arguments: create("Maintenance work").Arguments},
			agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: 5},
				Tool: agentwire.ToolDispatch, Arguments: move(omitted, 4).Arguments},
			agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: 6},
				Tool: agentwire.ToolDispatch, Arguments: apitest.E4Rename(t, first, "Unapproved replacement title").Arguments})
		var refusedRows []string
		for line := range strings.Lines(logged.String()) {
			if strings.Contains(line, `msg="dispatch: the server refused a command-bar write outside its approved plan"`) && strings.Contains(line, "run="+plan.Run+" ") {
				_, row, _ := strings.Cut(strings.TrimSpace(line), " row=")
				refusedRows = append(refusedRows, row)
			}
		}
		if slices.Sort(refusedRows); !slices.Equal(refusedRows, []string{"0", "4", "5", "6"}) {
			t.Fatalf("the server's log records refused writes of rows %v, want row 0, which Propose sends before the approval, and the three refused rows 4, 5 and 6", refusedRows)
		}

		applied := w.Issues(t)
		if len(applied) != len(before)+2 {
			t.Fatalf("split must create only its two approved issues: %+v", applied)
		}
		find := func(issues []apitest.CommandIssue, title string) apitest.CommandIssue {
			t.Helper()
			at := slices.IndexFunc(issues, func(issue apitest.CommandIssue) bool { return issue.Title == title })
			if at < 0 {
				t.Fatalf("missing %q in %+v", title, issues)
			}
			return issues[at]
		}
		dock, crew := find(applied, "Dock work"), find(applied, "Crew work")
		if dock.Parent != parent || crew.Parent != parent || find(applied, "Reviewed timetable").Parent != dock.Key ||
			find(applied, "Crew rota").Parent != crew.Key || find(applied, "Maintenance schedule").Parent != parent {
			t.Fatalf("child moves did not use their own approved create results: %+v", applied)
		}
		if dock.Status == "done" || crew.Status == "done" {
			t.Fatalf("new issues were not open before Undo: dock=%+v crew=%+v", dock, crew)
		}

		const later = "Bob's revised timetable"
		res = apitest.DispatchRequest(t, w.Bob, http.MethodPatch, "/api/v2/issues/"+first, map[string]string{"title": later}, "")
		apitest.RequireCommandStatus(t, "Bob edits after the run", res, http.StatusOK)
		var editor string
		if err := w.Db.Pool.QueryRow(t.Context(), `select actor->>'id' from events where issue_key = $1
			and type = 'issue.updated' order by seq desc limit 1`, first).Scan(&editor); err != nil || editor != apitest.CommandWitnessBob {
			t.Fatalf("the later edit was not recorded as Bob's: actor=%q err=%v", editor, err)
		}
		res = apitest.ReverseCommand(w.Alice, path)
		apitest.RequireCommandStatus(t, "Undo via PUT /api/v2/going-runs/{id}/reversal", res, http.StatusOK)
		outcome := apitest.DecodeBody[struct {
			Lines []struct {
				Row    int
				Fields []struct {
					Field string
					OK    bool
					By    *struct{ ID string }
				}
			}
		}](t, res)
		var reversed []int
		var keptBob bool
		for _, line := range outcome.Lines {
			reversed = append(reversed, line.Row)
			for _, field := range line.Fields {
				keptBob = keptBob || line.Row == 6 && field.Field == "title" && !field.OK && field.By != nil && field.By.ID == apitest.CommandWitnessBob
			}
		}
		if !slices.Equal(reversed, []int{6, 3, 2, 1, 0}) || !keptBob {
			t.Fatalf("Undo did not handle the landed rows newest first and name Bob's retained edit: %s", res.Body)
		}
		undone := w.Issues(t)
		if len(undone) != len(applied) || find(undone, later).Parent != parent || find(undone, "Crew rota").Parent != parent ||
			find(undone, "Maintenance schedule").Parent != parent || find(undone, "Dock work").Status != "done" ||
			find(undone, "Crew work").Status != "done" {
			t.Fatalf("Undo must restore both moves, close both creates and keep Bob's title: %+v", undone)
		}
		var posts int
		if err := w.Db.Pool.QueryRow(t.Context(), `select
			(select count(*) from messages where issue_key in ($1, $2)) +
			(select count(*) from comments where issue_key in ($1, $2))`, dock.Key, crew.Key).Scan(&posts); err != nil || posts != 0 {
			t.Fatalf("closing the two created issues must not post: count=%d err=%v", posts, err)
		}
	})

	t.Run("changed_item_requires_a_fresh_review_without_writing", func(t *testing.T) {
		claimClock := clocktest.New(time.Now())
		w := testserver.NewCookieCommandWitnessOn(t, testserver.TestServerOptions{
			Store:           storetest.Open(t),
			GoingClaimClock: claimClock,
		})
		issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original tide chart")
		before := w.Issues(t)
		path, client := w.Propose(t, "Rename the tide chart", apitest.E4Rename(t, issue, "Published tide chart"))
		shown := w.ReadPlan(t, path)
		w.Unchanged(t, before)

		const later = "Bob's tide chart"
		res := apitest.DispatchRequest(t, w.Bob, http.MethodPatch, "/api/v2/issues/"+issue, map[string]string{"title": later}, "")
		apitest.RequireCommandStatus(t, "Bob edits the shown item", res, http.StatusOK)
		apitest.E4IssueTitle(t, w.Alice, issue, "", later)
		afterBob := w.Issues(t)
		res = w.Review(t, path, shown, apitest.CommandTick{Row: 0, Tick: true})
		if res.Code == http.StatusConflict {
			if code := apitest.DecodeBody[struct{ Code string }](t, res).Code; code != "GOING_PLAN_CHANGED" {
				t.Fatalf("stale review refused for the wrong reason: %s", res.Body)
			}
		} else {
			apitest.RequireCommandStatus(t, "re-review via PUT /api/v2/going-runs/{id}/plan-review", res, http.StatusOK)
		}
		w.Unchanged(t, afterBob)
		type claimReply struct {
			answer agentwire.ClaimAnswer
			err    error
		}
		claimed := make(chan claimReply, 1)
		go func() {
			answer, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "stale-review-witness"})
			claimed <- claimReply{answer: answer, err: err}
		}()
		const idleClaimWait = 25 * time.Second
		deadlines := testwait.UntilBeforeAnswer(t, "the idle claim timer to arm", "the stale worker claim", claimed, func() ([]time.Time, bool) {
			armed := claimClock.Armed()
			return armed, len(armed) != 0
		})
		wantDeadline := claimClock.Now().Add(idleClaimWait)
		if !slices.Equal(deadlines, []time.Time{wantDeadline}) {
			t.Fatalf("worker claim timers = %v, want one at %v (idle wait %v)", deadlines, wantDeadline, idleClaimWait)
		}
		claimClock.Advance(idleClaimWait - time.Nanosecond)
		select {
		case early := <-claimed:
			t.Fatalf("worker claim ended before its idle deadline: %+v, %v", early.answer.Run, early.err)
		default:
		}
		claimClock.Advance(time.Nanosecond)
		claim := testwait.Receive(t, "the stale worker claim to end at its idle deadline", claimed)
		if claim.err != nil || claim.answer.Run != nil {
			t.Fatalf("stale approval released work to a worker: %+v, %v", claim.answer.Run, claim.err)
		}
		fresh := w.ReadPlan(t, path)
		if fresh.Version == shown.Version || fresh.State != "waiting" || len(fresh.Rows) != 1 || fresh.Rows[0].State != "waiting" {
			t.Fatalf("stale approval did not produce a fresh waiting revision: shown=%+v fresh=%+v", shown, fresh)
		}
		var now struct{ Title string }
		if err := json.Unmarshal(fresh.Rows[0].Before, &now); err != nil || now.Title != later {
			t.Fatalf("the refreshed row must show Bob's title for review: %s, %v", fresh.Rows[0].Before, err)
		}
		res = w.Review(t, path, fresh, apitest.CommandTick{Row: 0, Tick: true})
		apitest.RequireCommandStatus(t, "approve the refreshed version", res, http.StatusOK)
		claimClock.MoveAtEachArm(t)
		apitest.ApplyCommandRows(t, client, fresh.Run, []int{0})
		apitest.E4IssueTitle(t, w.Alice, issue, "", "Published tide chart")
	})

	t.Run("failed_create_blocks_a_dependent_move", func(t *testing.T) {
		w := testserver.NewCommandWitness(t)
		parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Summer ferry service")
		child := w.NewChild(t, "Put the fare chart at the gangway", parent)
		destination := w.NewChild(t, "Passenger communications", parent)
		const title = "Test the emergency navigation beacon"
		add := map[string]any{"project": apitest.CommandWitnessProject, "parent": parent, "title": title}
		moved := apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"parent": destination})
		moved.Needs = []int{0}
		path, client := w.Propose(t, "Create a beacon test, then move the fare chart",
			apitest.CommandCall(t, http.MethodPost, "/api/v2/issues", add), moved)
		plan := w.ReadPlan(t, path)
		review := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true})
		apitest.RequireCommandStatus(t, "approve the create and its dependent move via PUT /api/v2/going-runs/{id}/plan-review", review, http.StatusOK)

		bobCreated := apitest.DispatchRequest(t, w.Bob, http.MethodPost, "/api/v2/issues", add, "")
		apitest.RequireCommandStatus(t, "Bob creates the competing issue", bobCreated, http.StatusCreated)
		before := w.Issues(t)
		run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})
		create := run.Rows[0]
		createRequest := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &create.PlanRow, Tool: create.Tool, Arguments: create.Arguments}
		res, firstFrame := apitest.AgentSocketCallAnswer(t, client, createRequest)
		failedBody := `{"code":"POSSIBLE_DUPLICATE","message":"possible duplicate of ` + apitest.DecodeBody[struct{ Key string }](t, bobCreated).Key + `: ` + title + `"}`
		if res.Status != http.StatusConflict || string(res.Body) != failedBody || res.ContentType != "application/json" ||
			res.Cut || res.Replayed || res.ETag != "" || res.Decision != nil {
			t.Fatalf("the real issue-create route did not preserve its failed landing answer: %+v body=%q", res, res.Body)
		}
		requireLandings := func(want int) {
			t.Helper()
			landings, err := goingplan.Landings(t.Context(), w.Db.Pool, run.ID)
			if err != nil || len(landings) != want {
				t.Fatalf("persisted failed/skipped landings = %+v, %v; want %d", landings, err, want)
			}
			for i, landing := range landings {
				status, body, contentType, state := http.StatusConflict, failedBody, "application/json", "failed"
				if i == 1 {
					status, body, contentType, state = http.StatusFailedDependency, `{"code":"ROW_SKIPPED","message":"Change 1 was not made, and this one needs it."}`, "", "skipped"
				}
				if landing.Plan != plan.Number || landing.Row != i || landing.Step != step+i || landing.Call != 1 ||
					landing.Answer.Status != status || string(landing.Answer.Body) != body || landing.Answer.ContentType != contentType ||
					landing.Answer.Cut || landing.Answer.Replayed || landing.Answer.ETag != "" || landing.Answer.Decision != nil ||
					landing.Effect != nil || landing.Reversal != nil {
					t.Fatalf("persisted landing %d changed its refusal or acquired an effect: %+v body=%q", i, landing, landing.Answer.Body)
				}
				var persistedState string
				if err := w.Db.Pool.QueryRow(t.Context(), `select state from going_plan_rows where run_id=$1 and plan=$2 and row=$3`,
					run.ID, plan.Number, i).Scan(&persistedState); err != nil || persistedState != state {
					t.Fatalf("row %d state = %q, %v; want %q", i, persistedState, err, state)
				}
			}
		}
		requireLandings(1)
		replay, replayFrame := apitest.AgentSocketCallAnswer(t, client, createRequest)
		if replay.Status != res.Status || replay.ContentType != res.ContentType || !bytes.Equal(replay.Body, res.Body) ||
			!bytes.Equal(replayFrame, firstFrame) {
			t.Fatalf("same-key failed replay changed its sent bytes: first=%q replay=%q", firstFrame, replayFrame)
		}
		requireLandings(1)
		move := run.Rows[1]
		moveRequest := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step + 1, Call: 1, Kind: agentwire.KindRoute, Row: &move.PlanRow, Tool: move.Tool, Arguments: move.Arguments}
		skipped := apitest.AgentSocketCall(t, client, agentwire.CallCall, moveRequest)
		const skippedFrame = `{"error":{"code":"ROW_SKIPPED","message":"Change 1 was not made, and this one needs it."}}`
		if string(skipped) != skippedFrame {
			t.Fatalf("live skipped-row frame = %q, want %q", skipped, skippedFrame)
		}
		requireLandings(2)
		skippedReplay := apitest.AgentSocketCall(t, client, agentwire.CallCall, moveRequest)
		const skippedReplayFrame = `{"error":{"code":"ROW_SKIPPED","message":"a required change did not land"}}`
		if string(skippedReplay) != skippedReplayFrame {
			t.Fatalf("replayed skipped-row frame = %q, want %q", skippedReplay, skippedReplayFrame)
		}
		_, err := client.Call(t.Context(), moveRequest)
		apitest.RequireAgentCode(t, err, apicode.AgentRowSkipped.FrameName())
		_, finalReplayFrame := apitest.AgentSocketCallAnswer(t, client, createRequest)
		if !bytes.Equal(finalReplayFrame, firstFrame) {
			t.Fatalf("failed-row replay after the dependent skip changed bytes: first=%q replay=%q", firstFrame, finalReplayFrame)
		}
		requireLandings(2)
		w.Unchanged(t, before)
		read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
		apitest.RequireCommandStatus(t, "read the run", read, http.StatusOK)
		told := apitest.DecodeBody[going.GoingRunWithPlanForTest](t, read).Plan
		if told == nil || told.Titles[child] != "Put the fare chart at the gangway" || told.Titles[destination] != "Passenger communications" ||
			!strings.HasPrefix(told.Rows[0].Reason, "possible duplicate of ") || told.Rows[1].Reason != "Change 1 was not made, and this one needs it." {
			t.Fatalf("the person is not told why the rows failed: %s", read.Body)
		}
	})

	t.Run("renamed_canonical_refusal_keeps_its_v2_landing_code", func(t *testing.T) {
		w := testserver.NewCommandWitness(t)
		root := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry route ownership")
		child := w.NewChild(t, "Harbour route ownership", root)
		before := w.Issues(t)
		change := apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+root, map[string]any{"parent": child})
		path, client := w.Propose(t, "Move the ferry route under its harbour child", change)
		plan := w.ReadPlan(t, path)
		apitest.RequireCommandStatus(t, "approve the parent move", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
		run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
		row := run.Rows[0]
		request := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
			Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
		answer, firstFrame := apitest.AgentSocketCallAnswer(t, client, request)
		want := `{"code":"ISSUE_CYCLE","message":"would create a cycle: ` + root + ` → ` + child + ` → ` + root + `"}`
		if answer.Status != http.StatusConflict || string(answer.Body) != want || answer.ContentType != "application/json" ||
			answer.Cut || answer.Replayed {
			t.Fatalf("canonical v2 parent-cycle refusal changed its landing spelling: %+v body=%q", answer, answer.Body)
		}
		landings, err := goingplan.Landings(t.Context(), w.Db.Pool, run.ID)
		if err != nil || len(landings) != 1 {
			t.Fatalf("canonical cycle landings = %+v, %v; want one failed landing", landings, err)
		}
		landing := landings[0]
		if landing.Plan != plan.Number || landing.Row != 0 || landing.Step != step || landing.Call != 1 ||
			landing.Answer.Status != http.StatusConflict || string(landing.Answer.Body) != want ||
			landing.Answer.ContentType != "application/json" || landing.Effect != nil || landing.Reversal != nil {
			t.Fatalf("stored canonical cycle refusal = %+v body=%q", landing, landing.Answer.Body)
		}
		_, replayFrame := apitest.AgentSocketCallAnswer(t, client, request)
		if !bytes.Equal(firstFrame, replayFrame) {
			t.Fatalf("same-key canonical cycle replay changed bytes: first=%q replay=%q", firstFrame, replayFrame)
		}
		var state string
		var count int
		err = w.Db.Pool.QueryRow(t.Context(), `select state,
			(select count(*) from going_plan_landings where run_id=$1)
			from going_plan_rows where run_id=$1 and plan=$2 and row=0`, run.ID, plan.Number).Scan(&state, &count)
		if err != nil || state != "failed" || count != 1 {
			t.Fatalf("cycle replay changed the failed row: state=%q landings=%d err=%v", state, count, err)
		}
		w.Unchanged(t, before)
	})
}

// TestAnApprovedRowRunsOnlyAsItWasApproved sends, as the worker, the next approved row in its order
// with another value, with another target and with another tool. The row is approved and its turn has
// come, so only the comparison with the approved row can refuse these calls: each is refused for that
// reason and writes nothing. The row as it was approved then runs.
func TestAnApprovedRowRunsOnlyAsItWasApproved(t *testing.T) {
	t.Parallel()
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false)
	dock := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Dock timetable")
	crew := w.NewChild(t, "Crew rota", dock)
	bystander := w.NewChild(t, "Maintenance schedule", dock)
	path, client := w.Propose(t, "Rename the dock timetable and the crew rota",
		apitest.E4Rename(t, dock, "Winter timetable"), apitest.E4Rename(t, crew, "Winter rota"))
	plan := w.ReadPlan(t, path)
	if plan.State != "waiting" || len(plan.Rows) != 2 {
		t.Fatalf("the plan is %+v; want its two rows waiting", plan)
	}
	apitest.RequireCommandStatus(t, "approve both rows", w.Review(t, path, plan,
		apitest.CommandTick{Row: 0, Tick: true}, apitest.CommandTick{Row: 1, Tick: true}), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0, 1})
	runAsApproved := func(row agentwire.PlanRun) {
		t.Helper()
		result, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		if err != nil || result.Status < 200 || result.Status >= 300 || result.Cut {
			t.Fatalf("approved row %d, sent as it was approved: HTTP %d %s, %v", row.Row, result.Status, result.Body, err)
		}
		body := apitest.CommandJSON(t, map[string]any{
			"call":   map[string]any{"tool": row.Tool, "arguments": row.Arguments},
			"result": fmt.Sprintf("step %d, call 1: status %d\n%s", step, result.Status, result.Body),
		})
		if _, err := client.Step(t.Context(), agentwire.StepRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Kind: agentwire.StepTool, Body: body}); err != nil {
			t.Fatalf("save the result of row %d: %v", row.Row, err)
		}
		step++
	}
	runAsApproved(run.Rows[0])
	apitest.E4IssueTitle(t, w.Alice, dock, "", "Winter timetable")

	next := run.Rows[1]
	const mismatch = "the tool and arguments must match the approved row"
	for i, sent := range []struct {
		what      string
		tool      string
		arguments json.RawMessage
	}{
		{"another value", next.Tool, apitest.E4Rename(t, crew, "Unapproved rota").Arguments},
		{"another target", next.Tool, apitest.E4Rename(t, bystander, "Winter rota").Arguments},
		{"another tool", "dispatch_whoami", next.Arguments},
	} {
		answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: i + 2, Kind: agentwire.KindRoute, Row: &next.PlanRow, Tool: sent.tool, Arguments: sent.arguments})
		if err == nil || !strings.Contains(err.Error(), apicode.AgentWriteNotApproved.FrameName()) || !strings.Contains(err.Error(), mismatch) {
			t.Errorf("approved row %d, sent in its turn with %s, is answered HTTP %d %s, %v; want %s: %s",
				next.Row, sent.what, answer.Status, answer.Body, err, apicode.AgentWriteNotApproved.FrameName(), mismatch)
		}
		apitest.E4IssueTitle(t, w.Alice, crew, "", "Crew rota")
		apitest.E4IssueTitle(t, w.Alice, bystander, "", "Maintenance schedule")
	}
	if tries := w.ReadPlan(t, path).Rows[1].Tries; tries != 0 {
		t.Fatalf("approved row %d, refused as not approved 3 times, reads %d tries of its change; want 0, as it was not sent", next.Row, tries)
	}

	runAsApproved(next)
	apitest.E4IssueTitle(t, w.Alice, crew, "", "Winter rota")
	apitest.E4IssueTitle(t, w.Alice, bystander, "", "Maintenance schedule")
	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
}

func approvedSuggestions(t *testing.T, w testserver.CommandWitness, documents ...testserver.CommandDocumentFixture) (path string, client agentwire.Client, calls []agentwire.CallRequest) {
	t.Helper()
	var changes []agentwire.PlanChange
	var ticks []apitest.CommandTick
	var want []int
	for index, document := range documents {
		changes = append(changes, document.SuggestChange(t))
		ticks, want = append(ticks, apitest.CommandTick{Row: index, Tick: true}), append(want, index)
	}
	path, client = w.Propose(t, testserver.CommandDocumentWords, changes...)
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the suggestions", w.Review(t, path, plan, ticks...), http.StatusOK)
	run, step := apitest.ClaimCommandRows(t, client, plan.Run, want)
	for index, row := range run.Rows {
		calls = append(calls, agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step + index, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	}
	if _, err := w.Db.Pool.Exec(t.Context(), `update going_runs set lease_ends_at = statement_timestamp() + interval '1 hour' where id = $1::uuid`, run.ID); err != nil {
		t.Fatalf("keep the run's lease as its agent does by renewing it: %v", err)
	}
	return path, client, calls
}

func onAnotherIssue(t *testing.T, f testserver.CommandDocumentFixture) testserver.CommandDocumentFixture {
	t.Helper()
	created := apitest.DispatchRequest(t, f.Alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.CommandWitnessProject, "title": "Harbour signs", "spec": testserver.CommandDocumentBefore, "force": true}, "")
	apitest.RequireCommandStatus(t, "create another issue", created, http.StatusCreated)
	issue := apitest.DecodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	return testserver.CommandDocumentFixture{CommandWitness: f.CommandWitness, Issue: issue.Key, Artifact: issue.PrimaryArtifactID}
}

func documentBeside(t *testing.T, f testserver.CommandDocumentFixture, name string) testserver.CommandDocumentFixture {
	t.Helper()
	created := apitest.DispatchRequest(t, f.Alice, http.MethodPost, "/api/v1/issues/"+f.Issue+"/artifacts", map[string]any{"name": name, "content": testserver.CommandDocumentBefore}, "")
	apitest.RequireCommandStatus(t, "create a document of the issue", created, http.StatusCreated)
	return testserver.CommandDocumentFixture{CommandWitness: f.CommandWitness, Issue: f.Issue, Artifact: apitest.DecodeBody[struct {
		Artifact struct{ ID string }
	}](t, created).Artifact.ID}
}

func (e e4PlanCallResult) requireCarriedOut(t *testing.T) {
	t.Helper()
	if e.err != nil || e.answer.Status != http.StatusCreated {
		t.Fatalf("an approved row on a busy issue answered HTTP %d %s, %v; want it carried out", e.answer.Status, e.answer.Body, e.err)
	}
}

func refusedTurns(t *testing.T, registry *metrics.Registry, outcome string) int {
	t.Helper()
	const name = "envoy_dispatch_owner_turn_wait_seconds"
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if count, found := strings.CutPrefix(line, name+`_count{writer="request",outcome="`+outcome+`"} `); found {
			refused, err := strconv.Atoi(count)
			if err != nil {
				t.Fatalf("the value of %q: %v", line, err)
			}
			return refused
		}
	}
	return 0
}

func TestAnEditedTitleOfANewIssueIsTheTitleItIsFiledWith(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Summer ferry service")
	const planned, edited = "Test the navigation beacon", "Test the beacon at the harbour mouth"
	add := map[string]any{"project": apitest.CommandWitnessProject, "title": planned, "spec": "Run the beacon for ten minutes."}
	path, client := w.Propose(t, "Create a beacon test", apitest.CommandCall(t, http.MethodPost, "/api/v2/issues", add))
	plan := w.ReadPlan(t, path)
	if row := plan.Rows[0]; row.Class != "create_plain" || !slices.Contains(row.Editable, "title") || !strings.Contains(string(row.After), `"spec":"Run the beacon for ten minutes."`) {
		t.Fatalf("the new issue's row is %q with editable %v and after %s, want a create that shows its spec and whose title the review may change", row.Class, row.Editable, row.After)
	}
	review := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true, Values: map[string]string{"title": edited}})
	apitest.RequireCommandStatus(t, "approve the new issue with its title edited", review, http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	var titles []string
	for _, issue := range w.Issues(t) {
		titles = append(titles, issue.Title)
	}
	if !slices.Contains(titles, edited) || slices.Contains(titles, planned) {
		t.Fatalf("the project holds %q, want the edited title %q and not the planned one", titles, edited)
	}
}

func awaitConnections(t *testing.T, database *store.Store, what string, want int32) {
	t.Helper()
	testwait.Until(t, what, func() (int32, bool) {
		acquired := database.Pool.Stat().AcquiredConns()
		return acquired, acquired == want
	})
}

// A busy issue refuses the write of an approved row by either limit, with nothing stored. The row
// stays approved, tries again without a connection of its own in between, and is carried out once
// when the issue is free.
func TestABusyIssueNeverEndsAnApprovedRow(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, outcome string
		waiting       int
		limit         func(w testserver.CommandWitness, limits *store.TurnLimits)
	}{
		{"at the end of its own wait, where no request has a limit", "expired", 0, func(w testserver.CommandWitness, _ *store.TurnLimits) {
			*api.ServerGoingTurnLimitForTest(w.Server) = 200 * time.Millisecond
		}},
		{"behind a full queue", "full", 2, func(_ testserver.CommandWitness, limits *store.TurnLimits) { limits.Requests = 2 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newHeaderCommandWitness(t)
			registry := metrics.New()
			w.Db.Pool.RegisterTurnMetrics(registry)
			document := testserver.SeedCommandDocument(t, w)
			issue := document.Issue
			path, client, calls := approvedSuggestions(t, w, document)
			limits := w.Db.Pool.TurnLimits()
			test.limit(w, &limits)
			w.Db.Pool.SetTurnLimitsForTest(limits)

			testserver.AwaitSettled(t, w.Db, document.Artifact)
			hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, w.Db), issue)
			comments := make(chan int, test.waiting)
			for range test.waiting {
				go func() {
					comments <- apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "It waits."}, "").Code
				}()
			}
			inLine := int32(min(test.waiting, 1))
			if test.waiting > 0 {
				storetest.WaitForLockWaiters(t, hold.Tx, 1)
				testwait.Until(t, "the other comments to wait in memory", func() (int, bool) {
					waiting := w.Db.Pool.WritersInMemoryForTest()
					return waiting, waiting == test.waiting-1
				})
			}
			ended := e4CallPlanAsynchronously(t.Context(), client, calls[0])
			still := func() {
				select {
				case early := <-ended:
					t.Fatalf("the row ended while its issue was busy: HTTP %d %s, %v", early.answer.Status, early.answer.Body, early.err)
				default:
				}
			}
			testwait.Until(t, "the busy issue to refuse the row twice", func() (int, bool) {
				still()
				refused := refusedTurns(t, registry, test.outcome)
				return refused, refused >= 2
			})
			testwait.Until(t, "the row to hold no connection between two tries", func() (int32, bool) {
				still()
				acquired := w.Db.Pool.Stat().AcquiredConns()
				return acquired, acquired == inLine
			})
			if state := w.ReadPlan(t, path).Rows[0].State; state != "approved" {
				t.Fatalf("the refused row stands as %q, want approved", state)
			}
			hold.Release()
			testwait.Receive(t, "the approved row to end", ended).requireCarriedOut(t)
			for range test.waiting {
				if code := testwait.Receive(t, "a comment that waited", comments); code != http.StatusCreated {
					t.Errorf("a comment that waited answered HTTP %d, want 201", code)
				}
			}
			if state := w.ReadPlan(t, path).Rows[0].State; state != "done" {
				t.Fatalf("the row stands as %q once its issue was free, want done", state)
			}
			document.RequireSuggestions(t, 1, 1)
		})
	}
}

// A process carries out at most GoingCallSlots rows at once. Behind one busy issue each holds one
// connection while its write waits, one more stands in line for the lock, and none is held once
// every row waits for its next try.
func TestApprovedRowsBehindABusyIssueKeepToTheirConnections(t *testing.T) {
	t.Parallel()
	const rows, runsPerPerson = going.GoingCallSlotsForTest + 4, 3
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) { config.MaxConns = 3 * going.GoingCallSlotsForTest })
	w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{Store: database})
	registry := metrics.New()
	w.Db.Pool.RegisterTurnMetrics(registry)
	first := testserver.SeedCommandDocument(t, w)
	var client agentwire.Client
	var plans []func() string
	var artifacts []string
	var calls []agentwire.CallRequest
	for index := range rows {
		author := w
		author.Alice = w.Person(fmt.Sprintf("author-%d@d.example", index/runsPerPerson))
		document := first
		if index > 0 {
			document = documentBeside(t, first, fmt.Sprintf("harbour-%d.md", index))
		}
		path, agent, row := approvedSuggestions(t, author, document)
		client, calls, artifacts = agent, append(calls, row...), append(artifacts, document.Artifact)
		plans = append(plans, func() string { return author.ReadPlan(t, path).Rows[0].State })
	}
	limits := w.Db.Pool.TurnLimits()
	limits.Wait = 3 * time.Second
	w.Db.Pool.SetTurnLimitsForTest(limits)

	testserver.AwaitSettled(t, w.Db, artifacts...)
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, w.Db), first.Issue)
	ended := make([]<-chan e4PlanCallResult, 0, len(calls))
	for _, call := range calls {
		ended = append(ended, e4CallPlanAsynchronously(t.Context(), client, call))
	}
	type waitingRows struct {
		InMemory    int
		Connections int32
	}
	testwait.Until(t, "each row that runs to wait with the one connection that guards its run, and one of them in Postgres with a second", func() (waitingRows, bool) {
		now := waitingRows{w.Db.Pool.WritersInMemoryForTest(), w.Db.Pool.Stat().AcquiredConns()}
		return now, now == waitingRows{going.GoingCallSlotsForTest - 1, going.GoingCallSlotsForTest + 1}
	})
	limits.Wait = 50 * time.Millisecond
	w.Db.Pool.SetTurnLimitsForTest(limits)
	testwait.Until(t, "the busy issue to refuse each row that runs", func() (int, bool) {
		refused := refusedTurns(t, registry, "expired")
		return refused, refused >= going.GoingCallSlotsForTest
	})
	awaitConnections(t, w.Db, "no row to hold a connection between two tries", 0)
	hold.Release()
	for _, row := range ended {
		testwait.Receive(t, "an approved row to end", row).requireCarriedOut(t)
	}
	for index, plan := range plans {
		if state := plan(); state != "done" {
			t.Errorf("row %d stands as %q, want done", index, state)
		}
	}
	first.RequireSuggestions(t, rows, rows)
}

// While a busy issue refuses a row, a call for the next row of its run waits until the row has
// ended, also between two tries, and is then carried out.
func TestTheNextRowWaitsForARowThatABusyIssueRefuses(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	registry := metrics.New()
	w.Db.Pool.RegisterTurnMetrics(registry)
	first := testserver.SeedCommandDocument(t, w)
	documents := []testserver.CommandDocumentFixture{first, onAnotherIssue(t, first)}
	path, client, calls := approvedSuggestions(t, w, documents...)
	limits := w.Db.Pool.TurnLimits()
	limits.Wait = 200 * time.Millisecond
	w.Db.Pool.SetTurnLimitsForTest(limits)
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, w.Db), documents[0].Issue)
	ended := make([]<-chan e4PlanCallResult, len(calls))
	refusedAgain := func(more int) {
		t.Helper()
		before := refusedTurns(t, registry, "expired")
		testwait.Until(t, "the busy issue to refuse the first row", func() (int, bool) {
			for index, row := range ended {
				select {
				case early := <-row:
					t.Fatalf("row %d ended while the first row's issue was busy: HTTP %d %s, %v", index, early.answer.Status, early.answer.Body, early.err)
				default:
				}
			}
			refused := refusedTurns(t, registry, "expired") - before
			return refused, refused >= more
		})
	}
	for index, call := range calls {
		ended[index] = e4CallPlanAsynchronously(t.Context(), client, call)
		refusedAgain(index + 1)
	}
	hold.Release()
	for _, row := range ended {
		testwait.Receive(t, "a row to end", row).requireCarriedOut(t)
	}
	for index, row := range w.ReadPlan(t, path).Rows {
		if row.State != "done" {
			t.Errorf("row %d stands as %q, want done", index, row.State)
		}
		documents[index].RequireSuggestions(t, 1, 1)
	}
}

type undoCall struct{}

type undoClock struct {
	*clocktest.Fake
	mu     sync.Mutex
	pause  time.Time
	limits atomic.Int32
}

func (c *undoClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx.Value(undoCall{}) != nil {
		ends := c.Now().Add(d)
		c.mu.Lock()
		c.pause = ends
		c.mu.Unlock()
	}
	return c.Fake.Sleep(ctx, d)
}

func (c *undoClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	limited, cancel := c.Fake.WithTimeout(ctx, d)
	return limited, c.counted(ctx, cancel)
}

func (c *undoClock) WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	limited, cancel := c.Fake.WithTimeoutCause(ctx, d, cause)
	return limited, c.counted(ctx, cancel)
}

func (c *undoClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	limited, cancel := c.Fake.WithDeadline(ctx, at)
	return limited, c.counted(ctx, cancel)
}

func (c *undoClock) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	limited, cancel := c.Fake.WithDeadlineCause(ctx, at, cause)
	return limited, c.counted(ctx, cancel)
}

func (c *undoClock) counted(ctx context.Context, cancel context.CancelFunc) context.CancelFunc {
	if ctx.Value(undoCall{}) == nil {
		return cancel
	}
	c.limits.Add(1)
	ended := sync.OnceFunc(func() { c.limits.Add(-1) })
	return func() {
		cancel()
		ended()
	}
}

func (c *undoClock) pausesIn(armed []time.Time) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pause, slices.ContainsFunc(armed, c.pause.Equal)
}

type busyUndo struct {
	testserver.CommandDocumentFixture
	pauses   *undoClock
	registry *metrics.Registry
	hold     *lockstep.Hold
	run      string
}

func undoBehindABusyIssue(t *testing.T) busyUndo {
	t.Helper()
	pauses := &undoClock{Fake: clocktest.New(time.Now())}
	f := testserver.SeedCommandDocument(t, testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{Clock: pauses}))
	registry := metrics.New()
	f.Db.Pool.RegisterTurnMetrics(registry)
	plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
	*api.ServerGoingTurnLimitForTest(f.Server) = 200 * time.Millisecond
	testserver.AwaitSettled(t, f.Db, f.Artifact)
	return busyUndo{
		CommandDocumentFixture: f, pauses: pauses, registry: registry, run: apitest.CommandBarRuns + "/" + plan.Run,
		hold: apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, f.Db), f.Issue),
	}
}

func (f busyUndo) reverse(ctx context.Context) *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	f.Alice.ServeHTTP(answer, httptest.NewRequest(http.MethodPut, f.run+"/reversal", nil).
		WithContext(context.WithValue(ctx, undoCall{}, true)))
	return answer
}

func TestAnUndoWhoseCallerLeavesWhileItWaitsIsNotCarriedOut(t *testing.T) {
	t.Parallel()
	f := undoBehindABusyIssue(t)
	caller, leave := context.WithCancel(t.Context())
	defer leave()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		f.reverse(caller)
	}()
	testwait.Until(t, "the undo to pause after the busy issue refused a try (the tries refused, and the clock's timers)", func() (string, bool) {
		select {
		case <-ended:
			t.Fatal("the undo ended while its issue was busy and its caller waited")
		default:
		}
		refused := refusedTurns(t, f.registry, "expired")
		armed := f.pauses.Armed()
		_, pauses := f.pauses.pausesIn(armed)
		return fmt.Sprintf("%d refused, timers %v", refused, armed), refused >= 1 && pauses
	})
	leave()
	testwait.Receive(t, "the undo to end once its caller left", ended)
	awaitConnections(t, f.Db, "the undo whose caller left to hold no connection", 0)
	if again, pauses := f.pauses.pausesIn(f.pauses.Armed()); pauses {
		t.Errorf("the undo whose caller left tries again at %v", again)
	}
	f.hold.Release()
	f.pauses.Advance(going.GoingCallTimeForTest)
	f.RequireSuggestions(t, 1, 1)
	apitest.RequireCommandStatus(t, "undo the run for a caller who stays", apitest.ReverseCommand(f.Alice, f.run), http.StatusOK)
	f.RequireSuggestions(t, 1, 0)
}

// The undo of a row is refused by a busy issue as the row is, and is sent again the same way for as
// long as its caller waits.
func TestABusyIssueNeverEndsTheUndoOfARow(t *testing.T) {
	t.Parallel()
	f := undoBehindABusyIssue(t)
	pauses, registry := f.pauses, f.registry
	undone := make(chan *httptest.ResponseRecorder, 1)
	go func() { undone <- f.reverse(t.Context()) }()
	still := func() {
		select {
		case early := <-undone:
			t.Fatalf("the undo ended while its issue was busy: HTTP %d %s", early.Code, early.Body)
		default:
		}
	}
	for try := 1; try <= 3; try++ {
		testwait.Until(t, fmt.Sprintf("the busy issue to refuse try %d of the undo", try), func() (int, bool) {
			still()
			refused := refusedTurns(t, registry, "expired")
			return refused, refused >= try
		})
		testwait.Until(t, "the undo to pause before its next try (the clock's timers)", func() ([]time.Time, bool) {
			still()
			armed := pauses.Armed()
			_, waits := pauses.pausesIn(armed)
			return armed, waits
		})
		awaitConnections(t, f.Db, "the undo to hold no connection between two tries", 0)
		if limits := pauses.limits.Load(); limits != 0 {
			t.Errorf("while the undo pauses, %d limits of its call run on the server's clock, want none", limits)
		}
		if try == 3 {
			*api.ServerGoingTurnLimitForTest(f.Server) = 0
			f.hold.Release()
		}
		pauses.AdvanceWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) { return pauses.pausesIn(armed) })
	}
	apitest.RequireCommandStatus(t, "undo the run once its issue is free", testwait.Receive(t, "the undo to end", undone), http.StatusOK)
	f.RequireSuggestions(t, 1, 0)
}

// A write the command bar sends in the server carries no credential of its own, so however long it
// waits before its body is read, past the age at which a person's own write resolves its credential
// again, it lands: the approved row, and the Undo of that row.
func TestABarWriteWhoseBodyIsReadLateStillLands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		undo bool
	}{{"the_approved_row", false}, {"its_undo", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const check = time.Second
			pauses := clocktest.New(time.Now())
			late := &lapsingStatement{at: 1, within: func(ctx context.Context) bool {
				_, sent := core.GoingWriteCheck(ctx)
				return sent
			}}
			late.lapse = func() { pauses.Advance(check + time.Nanosecond) }
			f := testserver.SeedCommandDocument(t, testserver.NewHeaderCommandWitnessWithOptions(t,
				testserver.TestServerOptions{Clock: pauses, CredentialCheck: check, Tracer: late}))
			late.armed.Store(!tc.undo)
			plan := f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0)
			f.RequireSuggestions(t, 1, 1)
			if tc.undo {
				late.armed.Store(true)
				apitest.RequireCommandStatus(t, "undo the row whose write was read late",
					apitest.ReverseCommand(f.Alice, apitest.CommandBarRuns+"/"+plan.Run), http.StatusOK)
				f.RequireSuggestions(t, 1, 0)
			}
			if late.seen.Load() == 0 {
				t.Fatal("no write of the command bar sent a statement, so none was read late")
			}
		})
	}
}

// The undo of a row that a later writer changed restores nothing and only keeps its receipt. A busy
// issue refuses that write, and the undo answers the refusal.
func TestTheUndoOfAChangedRowNamesTheRefusalOfABusyIssueInItsDocument(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original tide chart")
	path, client := w.Propose(t, "Rename the tide chart", apitest.E4Rename(t, issue, "Published tide chart"))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the rename", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	apitest.RequireCommandStatus(t, "Bob renames it after the run", apitest.DispatchRequest(t, w.Bob, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]string{"title": "Bob's tide chart"}, ""), http.StatusOK)

	limits := w.Db.Pool.TurnLimits()
	waits := limits
	waits.Wait = 100 * time.Millisecond
	w.Db.Pool.SetTurnLimitsForTest(waits)
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, w.Db), issue)
	refused := apitest.ReverseCommand(w.Alice, path)
	if code := apitest.RefusalCode(refused.Body.Bytes()); refused.Code != http.StatusTooManyRequests || code != apicode.EditQueueFull.Name() {
		t.Errorf("the undo behind a busy issue answered HTTP %d %s, want 429 EDIT_QUEUE_FULL", refused.Code, refused.Body)
	}
	hold.Release()
	w.Db.Pool.SetTurnLimitsForTest(limits)
	apitest.RequireCommandStatus(t, "the same undo once its issue is free", apitest.ReverseCommand(w.Alice, path), http.StatusOK)
	apitest.E4IssueTitle(t, w.Alice, issue, "", "Bob's tide chart")
}

// TestAPlanRowTurnsOnACheckInThroughThePatchOfItsIssue: a check-in is a part of the issue, set
// through PATCH /api/v2/issues/{key}, so a plan row of the command bar turns one on there, and the
// run's person owns it as they would after their own write.
func TestAPlanRowTurnsOnACheckInThroughThePatchOfItsIssue(t *testing.T) {
	t.Parallel()
	const session = "ses-ferry-check-in"
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	posted := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Report the ferry times here."}, "")
	if posted.Code/100 != 2 {
		t.Fatalf("start the thread of the check-in: %d %s", posted.Code, posted.Body)
	}
	thread := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, posted).ID
	apitest.SeedExec(t, w.Db, "let the listener list the session", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array($2::text))), now(), now() + interval '1 hour')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
			sent_at = excluded.sent_at, expires_at = excluded.expires_at`, session, apitest.CommandWitnessProject)
	path, client := w.Propose(t, "Check in on the ferry work every two hours", apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue,
		map[string]any{"check_in": map[string]any{"thread_id": thread, "session_id": session}}))
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the check-in", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	read := apitest.DispatchRequest(t, w.Alice, http.MethodGet, "/api/v2/issues/"+issue+"?include=check_in", nil, "")
	apitest.RequireCommandStatus(t, "read the issue with its check-in", read, http.StatusOK)
	got := apitest.DecodeBody[struct {
		CheckIn *struct {
			ThreadID  string `json:"thread_id"`
			SessionID string `json:"session_id"`
			Owner     string `json:"owner"`
			State     string `json:"state"`
		} `json:"check_in"`
	}](t, read).CheckIn
	if got == nil || got.ThreadID != thread || got.SessionID != session || got.Owner != apitest.CommandWitnessAlice || got.State != "active" {
		t.Fatalf("after the plan row %s reads the check-in %+v, want %s's active check-in of session %s in thread %s", issue, got, apitest.CommandWitnessAlice, session, thread)
	}
}
