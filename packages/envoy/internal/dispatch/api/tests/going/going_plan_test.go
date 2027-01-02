//go:build testhooks

package going_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func carryOutCommandRows(t *testing.T, client agentwire.Client, runID string, want []int) map[int]int {
	t.Helper()
	run, step := apitest.ClaimCommandRows(t, client, runID, want)
	answered := make(map[int]int)
	for _, row := range run.Rows {
		result, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		if err != nil {
			t.Fatalf("carry out row %d: %v", row.Row, err)
		}
		answered[row.Row] = result.Status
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
	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	return answered
}

func answersHandedOn(t *testing.T, w testserver.CommandWitness, published *apitest.RecordingOutboxPublisher, topic, ask string) []string {
	t.Helper()
	testwait.Until(t, "the outbox to publish every answer of ask "+ask, func() (int64, bool) {
		left := apitest.CountRows(t, w.Db, `select count(*) from event_delivery
			where type = 'ask.answered' and payload->>'id' = $1 and published_at is null`, ask)
		return left, left == 0
	})
	var answerers []string
	for _, item := range published.HandedOn(topic) {
		var event struct {
			Type  string `json:"type"`
			Actor struct {
				ID string `json:"id"`
			} `json:"actor"`
			Payload struct {
				ID string `json:"id"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the envelope handed on %s: %v", topic, err)
		}
		if event.Type == "ask.answered" && event.Payload.ID == ask {
			answerers = append(answerers, event.Actor.ID)
		}
	}
	return answerers
}

func askNodeFacts(t *testing.T, w testserver.CommandWitness, ask string) map[string]string {
	t.Helper()
	if marked := apitest.CountRows(t, w.Db, `select count(*) from asks where id = $1::uuid and node_kind is not null`, ask); marked != 1 {
		t.Fatalf("the row of ask %s names no node", ask)
	}
	facts := map[string]string{}
	for _, kind := range []string{graphstore.TupleAnswerState, graphstore.TupleAnswer, graphstore.TupleSelected, graphstore.TupleAnsweredAt, graphstore.TupleAnswerAct} {
		value, held, err := graphstoretest.CurrentValue(t.Context(), w.Db.Pool, graphstore.KindAsk, ask, kind)
		if err != nil {
			t.Fatal(err)
		}
		if held {
			facts[kind] = value
		}
	}
	relations, err := graphstore.CurrentOut(t.Context(), w.Db.Pool, graphstore.KindAsk, ask, []string{graphstore.TupleAnsweredBy, graphstore.TupleDecidedBy})
	if err != nil {
		t.Fatal(err)
	}
	for _, relation := range relations {
		if facts[relation.Kind.String()] != "" {
			facts[relation.Kind.String()] += ","
		}
		facts[relation.Kind.String()] += relation.ToKind + "/" + relation.ToID
	}
	return facts
}

func TestGoingCatalogueUsesNodeAndDomainOperations(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	published := testserver.RunRelayBeside(t, w.Server)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry schedule")
	blocker := w.FileIssue(t, "Dock repairs")
	hull := w.FileIssue(t, "Hull work")
	paint := w.FileIssue(t, "Paint the hull")
	open := w.SessionAsk(t, issue, "Should we ship the timetable?")
	taken := w.SessionAsk(t, issue, "Should we ship the rota?")
	bobs := apitest.DispatchRequest(t, w.Bob, http.MethodPost, "/api/v1/asks/"+taken.ID+"/answer", map[string]any{"selected": []string{"Ship"}}, "")
	apitest.RequireCommandStatus(t, "bob answers the rota ask first", bobs, http.StatusOK)
	bobAnswer := apitest.DecodeBody[model.Ask](t, bobs).Answer
	bobsNode := askNodeFacts(t, w, taken.ID)
	if bobsNode[graphstore.TupleAnswerState] != "answered" || bobsNode[graphstore.TupleAnsweredBy] != graphstore.KindPerson+"/"+apitest.CommandWitnessBob {
		t.Fatalf("the node of the ask bob answered holds %v, want answer_state answered and answered_by bob", bobsNode)
	}
	notes := apitest.UploadDocument(t, w.Alice, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nThe ferry leaves at nine.\n").Artifact.ID
	moving := apitest.UploadDocument(t, w.Alice, "/api/v1/issues/"+issue, "moving.md", "# Moving\n\nThe dock opens at eight.\n").Artifact.ID

	answer := func(selected string, replaces *time.Time) map[string]any {
		body := map[string]any{"state": "answered", "selected": []string{selected}, "expected_edited_at": nil}
		if replaces != nil {
			body["expected_answer_at"] = replaces.Format(time.RFC3339Nano)
		}
		return body
	}
	review := map[string]any{"state": "approved"}
	create := apitest.CommandCall(t, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": apitest.CommandWitnessProject, "parent": hull, "title": "Hull survey",
	})
	moveUnder := func(child string) agentwire.PlanChange {
		change := apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"parent": "$5"})
		change.Needs = []int{5}
		return change
	}
	path, client := w.Propose(t, "Answer the asks, approve the documents, block the schedule and survey the hull",
		apitest.CommandCall(t, http.MethodPut, "/api/v2/asks/"+open.ID+"/state", answer("Ship", nil)),
		apitest.CommandCall(t, http.MethodPut, "/api/v2/asks/"+taken.ID+"/state", answer("Hold", &bobAnswer.At)),
		apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+notes+"/reviews", review),
		apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+moving+"/reviews", review),
		apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"needs_add": []string{blocker}}),
		create, moveUnder(paint), moveUnder(hull))
	plan := w.ReadPlan(t, path)
	if len(plan.Rows) != 8 || plan.State != "waiting" {
		t.Fatalf("the plan holds %d rows in %s, want 8 waiting", len(plan.Rows), plan.State)
	}
	apitest.UploadDocument(t, w.Alice, "/api/v1/issues/"+issue, "moving.md", "# Moving\n\nThe dock opens at seven.\n")

	ticks := make([]apitest.CommandTick, len(plan.Rows))
	for row := range ticks {
		ticks[row] = apitest.CommandTick{Row: row, Tick: true}
	}
	if res := w.Review(t, path, plan, ticks...); res.Code != http.StatusOK && res.Code != http.StatusConflict {
		t.Fatalf("the approval of the plan as it was shown answered %d %s", res.Code, res.Body)
	}
	fresh := w.ReadPlan(t, path)
	if fresh.State != "waiting" || fresh.Version == plan.Version {
		t.Fatalf("after the new version of the moving document the plan is %s, want a new plan that waits", fresh.State)
	}
	apitest.RequireCommandStatus(t, "approve every row of the new plan", w.Review(t, path, fresh, ticks...), http.StatusOK)
	answered := carryOutCommandRows(t, client, plan.Run, []int{0, 1, 2, 3, 4, 5, 6, 7})

	want := map[int]int{
		0: http.StatusOK, 1: http.StatusForbidden, 2: http.StatusCreated, 3: http.StatusCreated,
		4: http.StatusOK, 5: http.StatusCreated, 6: http.StatusOK,
	}
	for row, status := range want {
		if answered[row] != status {
			t.Errorf("row %d answered %d, want %d", row, answered[row], status)
		}
	}
	if answered[7] < http.StatusBadRequest {
		t.Errorf("row 7, the move of the hull under its own new child, answered %d, want a refusal", answered[7])
	}
	states := make([]string, len(plan.Rows))
	for at, row := range w.ReadPlan(t, path).Rows {
		states[at] = row.State
	}
	if wantStates := []string{"done", "failed", "done", "done", "done", "done", "done", "failed"}; !slices.Equal(states, wantStates) {
		t.Errorf("the rows ended %v, want %v", states, wantStates)
	}

	if got := w.ReadAsk(t, open.ID); got.State != "answered" || got.Answer == nil ||
		model.CanonicalLogin(got.Answer.User) != apitest.CommandWitnessAlice || !slices.Equal(got.Answer.Selected, []string{"Ship"}) {
		t.Errorf("the ask alice may answer reads %+v, want her Ship answer", got.Answer)
	}
	if got := w.ReadAsk(t, taken.ID); got.Answer == nil || model.CanonicalLogin(got.Answer.User) != apitest.CommandWitnessBob ||
		!slices.Equal(got.Answer.Selected, []string{"Ship"}) {
		t.Errorf("the ask bob answered reads %+v, want bob's Ship answer kept", got.Answer)
	}
	if got := askNodeFacts(t, w, open.ID); got[graphstore.TupleAnswerState] != "answered" ||
		got[graphstore.TupleAnsweredBy] != graphstore.KindPerson+"/"+apitest.CommandWitnessAlice {
		t.Errorf("the node of the ask alice may answer holds %v, want answer_state answered and answered_by alice", got)
	}
	if got := askNodeFacts(t, w, taken.ID); !maps.Equal(got, bobsNode) {
		t.Errorf("the node of the ask bob answered holds %v after the refused row, want bob's answer unchanged: %v", got, bobsNode)
	}
	if actors := w.RunEvents(t, plan.Run, "ask.answered"); !slices.Equal(actors, []string{apitest.CommandWitnessAlice}) {
		t.Errorf("the run stored ask.answered events by %v, want one by alice", actors)
	}
	if got := w.Reviews(t, notes); len(got) != 1 || got[0].State != "approved" || got[0].Version != 1 ||
		model.CanonicalLogin(got[0].Actor.ID) != apitest.CommandWitnessAlice {
		t.Errorf("the reviews of the unchanged document are %+v, want alice's approval of version 1", got)
	}
	if got := w.Reviews(t, moving); len(got) != 1 || got[0].State != "approved" || got[0].Version != 2 {
		t.Errorf("the reviews of the document that moved before its approval are %+v, want the approval of version 2 that the new plan showed", got)
	}
	if got := w.Blockers(t, issue); !slices.Equal(got, []string{blocker}) {
		t.Errorf("the schedule is blocked by %v, want %s", got, blocker)
	}
	asker := contracts.LegacyAgentSubject(open.Author.ID)
	if got := answersHandedOn(t, w, published, asker, open.ID); !slices.Equal(got, []string{apitest.CommandWitnessAlice}) {
		t.Errorf("the asking session's topic %s was handed answers of the ask alice may answer by %v, want one by alice", asker, got)
	}
	if got := answersHandedOn(t, w, published, asker, taken.ID); !slices.Equal(got, []string{apitest.CommandWitnessBob}) {
		t.Errorf("the asking session's topic %s was handed answers of the ask bob answered by %v, want bob's alone", asker, got)
	}

	issues := w.Issues(t)
	find := func(key, title string) apitest.CommandIssue {
		t.Helper()
		at := slices.IndexFunc(issues, func(issue apitest.CommandIssue) bool { return key != "" && issue.Key == key || issue.Title == title })
		if at < 0 {
			t.Fatalf("no issue %s %q in %+v", key, title, issues)
		}
		return issues[at]
	}
	survey := find("", "Hull survey")
	if survey.Parent != hull || find(paint, "").Parent != survey.Key || find(hull, "").Parent != "" {
		t.Errorf("after the moves the survey is under %q, the paint issue under %q and the hull under %q; want %s, %s and none",
			survey.Parent, find(paint, "").Parent, find(hull, "").Parent, hull, survey.Key)
	}

	path, client = w.Propose(t, "Unblock the schedule",
		apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"needs_remove": []string{blocker}}))
	plan = w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the removal", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	if answered := carryOutCommandRows(t, client, plan.Run, []int{0}); answered[0] != http.StatusOK {
		t.Errorf("the removal of the blocker answered %d, want 200", answered[0])
	}
	if got := w.Blockers(t, issue); len(got) != 0 {
		t.Errorf("after the removal the schedule is blocked by %v, want nothing", got)
	}
}

func eventsHandedOnAbout(t *testing.T, w testserver.CommandWitness, published *apitest.RecordingOutboxPublisher, after int64, issue, document string) []string {
	t.Helper()
	testwait.Until(t, "the outbox to publish every event of "+issue+" and "+document, func() (int64, bool) {
		left := apitest.CountRows(t, w.Db, `select count(*) from event_delivery
			where id > $1 and (issue_key = $2 or artifact_id::text = $3) and published_at is null`, after, issue, document)
		return left, left == 0
	})
	published.Mu.Lock()
	defer published.Mu.Unlock()
	var handed []string
	for _, item := range published.Items {
		var event struct {
			ID         int64   `json:"id"`
			Type       string  `json:"type"`
			IssueKey   *string `json:"issue_key"`
			ArtifactID *string `json:"artifact_id"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the envelope handed on %s: %v", item.Topic, err)
		}
		if event.ID > after && (event.IssueKey != nil && *event.IssueKey == issue || event.ArtifactID != nil && *event.ArtifactID == document) {
			handed = append(handed, event.Type+" on "+item.Topic)
		}
	}
	return handed
}

func TestGoingCatalogueRefusesTheReviewAndBlockerLinksOfAClosedIssueThatItsPersonStillReads(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	published := testserver.RunRelayBeside(t, w.Server)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry schedule")
	kept, added := w.FileIssue(t, "Dock repairs"), w.FileIssue(t, "Pier lights")
	notes := apitest.UploadDocument(t, w.Alice, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nThe ferry leaves at nine.\n").Artifact.ID
	apitest.RequireCommandStatus(t, "block the schedule on the dock repairs", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]any{"needs_add": []string{kept}}, ""), http.StatusOK)
	apitest.RequireCommandStatus(t, "close the schedule", apitest.DispatchRequest(t, w.Alice, http.MethodPatch,
		"/api/v2/issues/"+issue, map[string]any{"status": "done"}, ""), http.StatusOK)
	for _, target := range []string{"/api/v2/issues/" + issue, "/api/v2/artifacts/" + notes} {
		apitest.RequireCommandStatus(t, "alice reads "+target, apitest.DispatchRequest(t, w.Alice, http.MethodGet, target, nil, ""), http.StatusOK)
	}
	var before int64
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&before); err != nil {
		t.Fatal(err)
	}

	path, client := w.Propose(t, "Approve the notes, block the schedule on the pier lights and unblock it from the dock repairs",
		apitest.CommandCall(t, http.MethodPost, "/api/v2/artifacts/"+notes+"/reviews", map[string]any{"state": "approved"}),
		apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"needs_add": []string{added}}),
		apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"needs_remove": []string{kept}}))
	plan := w.ReadPlan(t, path)
	ticks := make([]apitest.CommandTick, len(plan.Rows))
	for row := range ticks {
		ticks[row] = apitest.CommandTick{Row: row, Tick: true}
	}
	apitest.RequireCommandStatus(t, "approve every row", w.Review(t, path, plan, ticks...), http.StatusOK)
	answered := carryOutCommandRows(t, client, plan.Run, []int{0, 1, 2})

	for row, what := range []string{"the review of the notes", "the added blocker", "the removed blocker"} {
		if answered[row] != http.StatusConflict {
			t.Errorf("row %d, %s, answered %d, want 409", row, what, answered[row])
		}
	}
	states := make([]string, len(plan.Rows))
	for at, row := range w.ReadPlan(t, path).Rows {
		states[at] = row.State
	}
	if want := []string{"failed", "failed", "failed"}; !slices.Equal(states, want) {
		t.Errorf("the rows ended %v, want %v", states, want)
	}
	if got := w.Reviews(t, notes); len(got) != 0 {
		t.Errorf("the notes of the closed schedule hold reviews %+v, want none", got)
	}
	if got := w.Blockers(t, issue); !slices.Equal(got, []string{kept}) {
		t.Errorf("the closed schedule is blocked by %v, want %s alone", got, kept)
	}
	if written := apitest.CountRows(t, w.Db, `select count(*) from events where id > $1 and (issue_key = $2 or artifact_id::text = $3)`,
		before, issue, notes); written != 0 {
		t.Errorf("the refused rows appended %d events of the schedule or its notes, want none", written)
	}
	if handed := eventsHandedOnAbout(t, w, published, before, issue, notes); len(handed) != 0 {
		t.Errorf("the refused rows had the outbox hand on %v, want nothing", handed)
	}
}
