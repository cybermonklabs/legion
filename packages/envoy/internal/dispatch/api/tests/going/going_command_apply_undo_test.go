//go:build testhooks

package going_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func newHeaderCommandWitness(t *testing.T) testserver.CommandWitness {
	t.Helper()
	return newHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{})
}

func newHeaderCommandWitnessWithOptions(t *testing.T, options testserver.TestServerOptions) testserver.CommandWitness {
	t.Helper()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, options)
	return headerCommandWitness(mux, db, served, t.Context())
}

func headerCommandWitness(mux http.Handler, db *store.Store, served *api.ServerForTest, ctx context.Context) testserver.CommandWitness {
	asPerson := func(login string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(identity.UserHeader, login)
			mux.ServeHTTP(w, r.WithContext(ctx))
		})
	}
	return testserver.CommandWitness{Db: db, Alice: asPerson(apitest.CommandWitnessAlice), Bob: asPerson(apitest.CommandWitnessBob), Server: served}
}

func TestSignedInCommandApprovalAndUndo(t *testing.T) {
	t.Parallel()
	t.Run("ordered_split_with_selective_approval_and_real_reversal", func(t *testing.T) {
		w := testserver.NewCommandWitness(t)
		parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
		first := w.NewChild(t, "Dock timetable", parent)
		second := w.NewChild(t, "Crew rota", parent)
		omitted := w.NewChild(t, "Maintenance schedule", parent)
		before := w.Issues(t)
		create := func(title string) agentwire.PlanChange {
			return agentwire.PlanChange{Tool: "dispatch_issue", Arguments: apitest.CommandJSON(t, map[string]string{
				"project": apitest.CommandWitnessProject, "parent": parent, "title": title,
			})}
		}
		move := func(issue string, slot int) agentwire.PlanChange {
			return agentwire.PlanChange{Tool: "dispatch_issue_update", Needs: []int{slot}, Arguments: apitest.CommandJSON(t, map[string]string{
				"issue": issue, "parent": fmt.Sprintf("$%d", slot),
			})}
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
				Tool: "dispatch_issue", Arguments: create("Maintenance work").Arguments},
			agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: 5},
				Tool: "dispatch_issue_update", Arguments: move(omitted, 4).Arguments},
			agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: 6},
				Tool: "dispatch_issue_update", Arguments: apitest.E4Rename(t, first, "Unapproved replacement title").Arguments})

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
		w := testserver.NewCommandWitness(t)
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
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "stale-review-witness"})
		if err != nil || claim.Run != nil {
			t.Fatalf("stale approval released work to a worker: %+v, %v", claim.Run, err)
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
		apitest.ApplyCommandRows(t, client, fresh.Run, []int{0})
		apitest.E4IssueTitle(t, w.Alice, issue, "", "Published tide chart")
	})

	t.Run("failed_create_blocks_a_dependent_move", func(t *testing.T) {
		w := testserver.NewCommandWitness(t)
		parent := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Summer ferry service")
		child := w.NewChild(t, "Put the fare chart at the gangway", parent)
		destination := w.NewChild(t, "Passenger communications", parent)
		const title = "Test the emergency navigation beacon"
		add := map[string]string{"project": apitest.CommandWitnessProject, "parent": parent, "title": title}
		path, client := w.Propose(t, "Create a beacon test, then move the fare chart",
			agentwire.PlanChange{Tool: "dispatch_issue", Arguments: apitest.CommandJSON(t, add)},
			agentwire.PlanChange{
				Tool: "dispatch_issue_update", Needs: []int{0},
				Arguments: apitest.CommandJSON(t, map[string]string{"issue": child, "parent": destination}),
			})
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
		const failedBody = `{"code":"POSSIBLE_DUPLICATE","message":"the write route refused the approved change"}`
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
					status, body, contentType, state = http.StatusFailedDependency, `{"code":"ROW_SKIPPED","message":"required row 0 did not land"}`, "", "skipped"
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
		const skippedFrame = `{"error":{"code":"ROW_SKIPPED","message":"required row 0 did not land"}}`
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
	})

	t.Run("renamed_canonical_refusal_keeps_its_v2_landing_code", func(t *testing.T) {
		w := testserver.NewCommandWitness(t)
		root := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry route ownership")
		child := w.NewChild(t, "Harbour route ownership", root)
		before := w.Issues(t)
		change := agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]string{
			"issue": root, "parent": child,
		})}
		path, client := w.Propose(t, "Move the ferry route under its harbour child", change)
		plan := w.ReadPlan(t, path)
		apitest.RequireCommandStatus(t, "approve the parent move", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
		run, step := apitest.ClaimCommandRows(t, client, plan.Run, []int{0})
		row := run.Rows[0]
		request := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
			Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
		answer, firstFrame := apitest.AgentSocketCallAnswer(t, client, request)
		const want = `{"code":"ISSUE_CYCLE","message":"the write route refused the approved change"}`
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
