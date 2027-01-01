//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiconversations "github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func createProofOutage(t *testing.T, request testserver.TourRequest, first *httptest.ResponseRecorder, created []createProofRow) {
	t.Helper()
	var answer core.LegionOutageRecordForTest
	if err := json.Unmarshal(first.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(request.Body)
	if err != nil {
		t.Fatal(err)
	}
	var input core.LegionOutageInputForTest
	if err := json.Unmarshal(encoded, &input); err != nil {
		t.Fatal(err)
	}
	if answer.Project != request.Path["key"] || answer.Item != input.Item || answer.Issue == "" || answer.Ended != (input.Action == "end") {
		t.Fatalf("outage ACK does not identify the requested item in the state that the request asks for: %+v", answer)
	}
	wantBody := fmt.Sprintf("Obligation %s of %s, episode %d, is in the outage.\n\nLast start error: %s", input.Kind, input.Subject, input.Episode, input.LastError)
	for _, row := range created {
		if row.Table == "comments" {
			if row.Body["issue_key"] != answer.Issue || row.Body["body"] != wantBody {
				t.Errorf("outage symptom comment does not match its acknowledged issue and requested obligation: %+v", row.Body)
			}
		}
		if row.Table == "issues" && row.Body["key"] != answer.Issue {
			t.Errorf("created outage issue differs from ACK: %+v", row.Body)
		}
		if row.Table == "core_outage_items" && (row.Body["project"] != answer.Project ||
			createProofText(row.Body["item"]) != fmt.Sprint(input.Item) || row.Body["dispatch_issue"] != answer.Issue) {
			t.Errorf("created outage item differs from ACK: %+v", row.Body)
		}
		if row.Table == "core_outage_effects" {
			if createProofText(row.Body["project"]) != answer.Project || createProofText(row.Body["item"]) != fmt.Sprint(input.Item) ||
				createProofText(row.Body["effect"]) != fmt.Sprint(input.Effect) || row.Body["operation"] != input.Action ||
				row.Body["kind"] != input.Kind || row.Body["subject"] != input.Subject ||
				createProofText(row.Body["episode"]) != fmt.Sprint(input.Episode) || row.Body["last_error"] != input.LastError {
				t.Errorf("outage effect differs from the acknowledged obligation: %+v", row.Body)
			}
		}
	}
}

func createProofReversal(t *testing.T, database *store.Store, request testserver.TourRequest, expected goingplan.Effect, plan, row int, first *httptest.ResponseRecorder, created []createProofRow) {
	t.Helper()
	var answer goingplan.Undo
	if err := json.Unmarshal(first.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Run != request.Path["id"] || len(answer.Lines) != 1 {
		t.Fatalf("suggestion reversal returned an unexpected run or receipt: %+v", answer)
	}
	line := answer.Lines[0]
	var effect goingplan.Effect
	var stored goingplan.UndoLine
	var storedPlan, storedRow, count int
	if err := database.Pool.QueryRow(t.Context(), `
		select plan, row, effect, reversal, count(*) over ()
		from going_plan_landings where run_id = $1::uuid order by plan, row`,
		answer.Run).Scan(&storedPlan, &storedRow, &effect, &stored, &count); err != nil {
		t.Fatal(err)
	}
	if count != 1 || storedPlan != plan || storedRow != row || !reflect.DeepEqual(effect, expected) ||
		line.Plan != plan || line.Row != row || !reflect.DeepEqual(line, stored) ||
		len(line.Fields) != 1 || line.Fields[0].Field != "suggestion" || !line.Fields[0].OK {
		t.Fatalf("reversal changed its captured landing or receipt: line=%+v stored=%+v effect=%+v want=%+v plan=%d row=%d count=%d", line, stored, effect, expected, plan, row, count)
	}
	for _, row := range created {
		if row.Table != "doc_updates" || createProofText(row.Body["artifact_id"]) != expected.Artifact {
			t.Errorf("suggestion reversal created an unrelated row: %v", row)
		}
	}
}

func createProofMessageReplay(t *testing.T, database *store.Store, first, replay *httptest.ResponseRecorder) {
	t.Helper()
	var original, repeated struct {
		ID         string          `json:"id"`
		Deliveries json.RawMessage `json:"deliveries"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &original); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(replay.Body.Bytes(), &repeated); err != nil {
		t.Fatal(err)
	}
	if original.ID == "" || repeated.ID != original.ID {
		t.Fatalf("message replay changed its identity: first=%s replay=%s", original.ID, repeated.ID)
	}
	stored := testserver.MessageAttempts(t, database, original.ID)
	if len(stored) != 1 {
		t.Fatalf("a targeted message stored %d delivery attempts, want exactly one", len(stored))
	}
	createProofEqualJSON(t, "replayed message deliveries", repeated.Deliveries, stored)
	var firstAttempts []json.RawMessage
	if err := json.Unmarshal(original.Deliveries, &firstAttempts); err != nil {
		t.Fatal(err)
	}
	if len(firstAttempts) != len(stored) {
		t.Fatalf("first message answer names %d attempts, stored %d", len(firstAttempts), len(stored))
	}
	for index, raw := range firstAttempts {
		var delivery model.MessageDelivery
		if err := json.Unmarshal(raw, &delivery); err != nil {
			t.Fatal(err)
		}
		wanted := stored[index]
		if delivery.State == "pending" && delivery.EnvelopeID == nil && (delivery.SessionID == "" || delivery.SessionID == wanted.SessionID) {
			wanted.State, wanted.SessionID, wanted.EnvelopeID = "pending", delivery.SessionID, nil
		}
		createProofEqualJSON(t, "first message attempt against stored or valid pre-relay state", raw, wanted)
	}
}

func createProofCommentReplay(t *testing.T, database *store.Store, first, replay *httptest.ResponseRecorder) {
	t.Helper()
	var original model.Comment
	var repeated struct {
		ID         string          `json:"id"`
		Deliveries json.RawMessage `json:"deliveries"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &original); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(replay.Body.Bytes(), &repeated); err != nil {
		t.Fatal(err)
	}
	if original.ID == "" || repeated.ID != original.ID {
		t.Fatalf("comment replay changed its identity: first=%s replay=%s", original.ID, repeated.ID)
	}
	rows, err := database.Pool.Query(t.Context(), `
		select comment_id::text, target, attempt, delivery, session_id, envelope_id, duplicate,
		       state, error, resolve_error, reply_id::text, created_at
		from comment_deliveries where comment_id::text = $1 order by target, attempt`, original.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	stored := []model.CommentDelivery{}
	for rows.Next() {
		delivery, err := conversationkit.ScanCommentDeliveryForTest(rows)
		if err != nil {
			t.Fatal(err)
		}
		stored = append(stored, delivery)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	createProofEqualJSON(t, "replayed full-comment deliveries", repeated.Deliveries, stored)
}

func createProofBroadcastReplay(t *testing.T, database *store.Store, first, replay *httptest.ResponseRecorder) {
	t.Helper()
	var original apiconversations.BroadcastCreatedForTest
	var repeated struct {
		ID         string `json:"id"`
		Recipients []struct {
			SessionID string `json:"session_id"`
			Message   struct {
				ID         string          `json:"id"`
				Deliveries json.RawMessage `json:"deliveries"`
			} `json:"message"`
		} `json:"recipients"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &original); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(replay.Body.Bytes(), &repeated); err != nil {
		t.Fatal(err)
	}
	if original.ID == "" || repeated.ID != original.ID || len(repeated.Recipients) != len(original.Recipients) {
		t.Fatalf("broadcast replay changed its identity or recipient set: first=%+v replay=%+v", original, repeated)
	}
	for index, recipient := range repeated.Recipients {
		prior := original.Recipients[index]
		id := recipient.Message.ID
		if id == "" || id != prior.Message.ID || recipient.SessionID != prior.SessionID {
			t.Fatalf("broadcast recipient replay changed its message identity: first=%+v replay=%+v", prior, recipient)
		}
		var belongs bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (select 1 from messages where id::text = $1 and broadcast_id::text = $2)`,
			id, original.ID).Scan(&belongs); err != nil {
			t.Fatal(err)
		}
		if !belongs {
			t.Fatalf("broadcast %s recipient message %s is not stored under that broadcast", original.ID, id)
		}
		createProofEqualJSON(t, "broadcast recipient replay deliveries", recipient.Message.Deliveries, testserver.MessageAttempts(t, database, id))
	}
}

func createProofOrphanedReplay(t *testing.T, database *store.Store, _ *httptest.ResponseRecorder, replay *httptest.ResponseRecorder) {
	t.Helper()
	var repeated model.Comment
	if err := json.Unmarshal(replay.Body.Bytes(), &repeated); err != nil {
		t.Fatal(err)
	}
	var orphaned bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce((anchor->>'orphaned')::boolean, false) from comments where id::text = $1`, repeated.ID).Scan(&orphaned); err != nil {
		t.Fatal(err)
	}
	if repeated.Anchor == nil || !orphaned || repeated.Anchor.Orphaned != orphaned {
		t.Errorf("deleted suggestion replay must return its stored orphaned anchor: replay=%+v stored=%v", repeated.Anchor, orphaned)
	}
}

func createProofEqualJSON(t *testing.T, what string, got, want any) {
	t.Helper()
	actual, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	expected, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if !apitest.JsonEqual(t, actual, string(expected)) {
		t.Errorf("%s differs from independently stored expectation: got=%s want=%s", what, actual, expected)
	}
}

func createProofFreshApprovalAck(t *testing.T, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusCreated {
		return
	}
	var result struct {
		Ask *struct {
			ID            string `json:"id"`
			OpenedEventID *int64 `json:"opened_event_id"`
		} `json:"ask"`
		Approval *struct {
			AskID *string `json:"ask_id"`
		} `json:"approval"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Ask == nil || result.Ask.ID == "" || result.Ask.OpenedEventID == nil || *result.Ask.OpenedEventID <= 0 ||
		result.Approval == nil || result.Approval.AskID == nil || *result.Approval.AskID == "" {
		t.Fatalf("fresh approval ACK omits its ask, approval ask identity or opening event: %s", answer.Body.String())
	}
	if result.Ask.ID != *result.Approval.AskID {
		t.Errorf("fresh approval ACK names different ask identities: ask=%s approval=%s", result.Ask.ID, *result.Approval.AskID)
	}
}

func createProofApprovalEffects(t *testing.T, request testserver.TourRequest, issue string, documents []model.AskApprovalDocument, selected string) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
	t.Helper()
	if issue == "" {
		t.Fatal("approval fixture names no expected issue owner")
	}
	state := "approved"
	if selected == "Request changes" {
		state = "changes_requested"
	}
	expected := make(map[string]int, len(documents))
	for _, document := range documents {
		expected[document.ArtifactID] = document.Version
	}
	if len(expected) != len(documents) || len(expected) == 0 {
		t.Fatalf("approval fixture has invalid covered document identities: %+v", documents)
	}
	return func(t *testing.T, _ *httptest.ResponseRecorder, created []createProofRow, _ []createProofEvent) {
		t.Helper()
		seen := map[string]int{}
		for _, row := range created {
			id := createProofText(row.Body["artifact_id"])
			if row.Table != "artifact_reviews" || expected[id] == 0 ||
				createProofText(row.Body["version"]) != fmt.Sprint(expected[id]) ||
				row.Body["state"] != state || row.Body["kind"] != "person" ||
				createProofText(row.Body["ask_id"]) != request.Path["id"] {
				t.Errorf("approval created an unexpected review row: %+v expected=%v state=%s", row, expected, state)
			}
			seen[id]++
		}
		for id := range expected {
			if seen[id] != 1 {
				t.Errorf("covered document %s has %d new reviews, want exactly one", id, seen[id])
			}
		}
	}
}

func createProofBeforeReversal(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
	t.Helper()
	var effect goingplan.Effect
	var plan, row, count int
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select plan, row, effect, count(*) over ()
		from going_plan_landings where run_id = $1::uuid order by plan, row`,
		request.Path["id"]).Scan(&plan, &row, &effect, &count); err != nil {
		t.Fatal(err)
	}
	if count != 1 || effect.Kind != "suggestion" || effect.Item == "" || effect.Artifact == "" || effect.Comment == "" {
		t.Fatalf("reversal fixture has no single identified suggestion landing: effect=%+v count=%d", effect, count)
	}
	readComment := func(t *testing.T) model.Comment {
		t.Helper()
		var comment model.Comment
		var anchor, suggestion []byte
		if err := tour.Database.Pool.QueryRow(t.Context(), `
			select id::text, issue_key, resolved, anchor, suggestion from comments where id::text = $1`,
			effect.Comment).Scan(&comment.ID, &comment.IssueKey, &comment.Resolved, &anchor, &suggestion); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(anchor, &comment.Anchor); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(suggestion, &comment.Suggestion); err != nil {
			t.Fatal(err)
		}
		if comment.ID != effect.Comment || comment.IssueKey == nil || *comment.IssueKey != effect.Item ||
			comment.Anchor == nil || comment.Anchor.ArtifactID != effect.Artifact || comment.Anchor.MarkID == "" || comment.Suggestion == nil {
			t.Fatalf("stored reversal comment does not match its effect: comment=%+v effect=%+v", comment, effect)
		}
		return comment
	}
	before := readComment(t)
	if before.Resolved || before.Suggestion.Accepted != nil {
		t.Fatalf("reversal fixture does not begin with an open stored suggestion: %+v", before)
	}
	mark := before.Anchor.MarkID
	if !createProofStoredMark(t, tour.Database, effect.Artifact, mark) {
		t.Fatal("stored document lacks the suggestion mark before reversal")
	}
	return func(t *testing.T, first *httptest.ResponseRecorder, created []createProofRow, _ []createProofEvent) {
		t.Helper()
		createProofReversal(t, tour.Database, request, effect, plan, row, first, created)
		if createProofStoredMark(t, tour.Database, effect.Artifact, mark) {
			t.Error("committed document still contains the reversed suggestion mark")
		}
		after := readComment(t)
		if !after.Resolved || after.Suggestion.Accepted == nil || *after.Suggestion.Accepted ||
			after.Anchor.MarkID != mark {
			t.Errorf("persisted reversal comment is not resolved/rejected with its original mark identity: %+v", after)
		}
	}
}

func createProofStoredMark(t *testing.T, database *store.Store, artifact, mark string) bool {
	t.Helper()
	var pendingPrune bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select 1 from doc_checkpoints where artifact_id = $1)`, artifact).Scan(&pendingPrune); err != nil {
		t.Fatal(err)
	}
	if pendingPrune {
		t.Fatal("reversal fixture has a pending prune checkpoint; raw update fold cannot establish its stored mark state")
	}
	rows, err := database.Pool.Query(t.Context(), `select update from doc_updates where artifact_id = $1 order by version`, artifact)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	document := crdt.New()
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&update); err != nil {
			t.Fatal(err)
		}
		if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
			t.Fatalf("fold stored document update: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	tree, err := pmdoc.Read(document.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, present := pmdoc.FindMark(tree, string(docs.MarkSuggestion), mark)
	return present
}

func createProofChangedOutage(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	encoded, err := json.Marshal(request.Body)
	if err != nil {
		t.Fatal(err)
	}
	var input core.LegionOutageInputForTest
	if err := json.Unmarshal(encoded, &input); err != nil {
		t.Fatal(err)
	}
	input.Effect++
	input.Episode++
	input.LastError = "A different valid keyed outage obligation."
	request.Body = input
	return request
}

func TestKeyedOutageChangedBodiesRemainValid(t *testing.T) {
	t.Parallel()
	outages := slices.DeleteFunc(createProofFixtures(api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))), func(fixture createProofFixture) bool {
		return !strings.HasSuffix(fixture.Route, "/legion-outages") || strings.HasPrefix(fixture.Variant, createProofOutageEnds)
	})
	if len(outages) != 2 {
		t.Fatalf("%d outage fixtures, want the opening join and the join of an open outage", len(outages))
	}
	for _, fixture := range outages {
		t.Run(fixture.Variant, func(t *testing.T) { createProofFreshOutageChange(t, fixture) })
	}
}

func createProofFreshOutageChange(t *testing.T, fixture createProofFixture) {
	t.Helper()
	tour, request := fixture.Setup(t, testserver.NewRouteTour(t))
	route := createProofRoute(t, tour, fixture.Route)
	first := tour.Send(t, route, request, uuid.NewString())
	if first.Code != fixture.Status {
		t.Fatalf("first outage body: %d %s", first.Code, first.Body.String())
	}
	createProofQuiet(t, tour)
	sources := createProofSources(t, tour, nil, nil)
	before, event := createProofRows(t, sources), apitest.LastEventID(t, tour.Database)
	changed := fixture.Change(t, request)
	buildEvents := fixture.ExpectEvents(t, tour, changed)
	consumed, finishConsumer := createProofConsumer(t, tour)
	answer := tour.Send(t, route, changed, uuid.NewString())
	if answer.Code != http.StatusOK || apitest.Replayed(answer) {
		t.Fatalf("changed outage body under a fresh key is not independently accepted: %d %s", answer.Code, answer.Body.String())
	}
	createProofQuiet(t, tour)
	created, stored, _, _ := createProofStored(map[string]int{"comments": 1, "core_outage_effects": 1}, before, createProofRows(t, sources))
	for _, problem := range stored {
		t.Error(problem)
	}
	createProofOutage(t, changed, answer, created)
	expected := buildEvents(t, answer, created)
	committed := createProofEvents(t, tour.Database, event)
	createProofAwaitConsumed(t, committed, consumed)
	finishConsumer()
	problems, _ := createProofCompareEvents(expected, committed, consumed())
	for _, problem := range problems {
		t.Error(problem)
	}
}

func createProofBeforeLens(t *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
	t.Helper()
	encoded, err := json.Marshal(request.Body)
	if err != nil {
		t.Fatal(err)
	}
	var input apiissues.LensInvocationInput
	if err := json.Unmarshal(encoded, &input); err != nil {
		t.Fatal(err)
	}
	return func(t *testing.T, first *httptest.ResponseRecorder, created []createProofRow, _ []createProofEvent) {
		t.Helper()
		var answer apiissues.LensInvokedForTest
		if err := json.Unmarshal(first.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if len(answer.Findings) != len(input.Findings) {
			t.Fatalf("lens ACK names %d findings, request requires %d", len(answer.Findings), len(input.Findings))
		}
		expected := [][2]string{{graphstore.KindLens, answer.Address}}
		for _, finding := range answer.Findings {
			expected = append(expected, [2]string{refs.BlockNodeKind, finding.Address})
		}
		createProofGraphCreations(t, created, expected)
	}
}

func createProofBeforeConversion(t *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
	t.Helper()
	encoded, err := json.Marshal(request.Body)
	if err != nil {
		t.Fatal(err)
	}
	var input struct {
		PreventedBy []apidocuments.PremortemEntry `json:"prevented_by"`
	}
	if err := json.Unmarshal(encoded, &input); err != nil {
		t.Fatal(err)
	}
	return func(t *testing.T, first *httptest.ResponseRecorder, created []createProofRow, _ []createProofEvent) {
		t.Helper()
		var answer apidocuments.PremortemReport
		if err := json.Unmarshal(first.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		if answer.Lens.Address == nil || answer.Document.MovedTo == nil || *answer.Lens.Address != *answer.Document.MovedTo ||
			len(answer.Risks) != len(input.PreventedBy) {
			t.Fatalf("conversion ACK must name one moved-to lens and %d requested risks: %+v", len(input.PreventedBy), answer)
		}
		expected := [][2]string{{graphstore.KindLens, *answer.Lens.Address}}
		for _, risk := range answer.Risks {
			if risk.Address == nil {
				t.Fatalf("conversion ACK omits the address of risk %d", risk.Number)
			}
			expected = append(expected, [2]string{graphstore.KindRisk, *risk.Address})
		}
		createProofGraphCreations(t, created, expected)
	}
}

func createProofGraphCreations(t *testing.T, created []createProofRow, expected [][2]string) {
	t.Helper()
	seen := map[[2]string]bool{}
	for _, item := range expected {
		ref, parsed := text.ParseRef(item[1], text.Origins{})
		if !parsed || ref.Kind != item[0] {
			t.Fatalf("created graph ACK has no canonical %s address: %q", item[0], item[1])
		}
		key := [2]string{ref.Kind, text.TargetID(ref)}
		if seen[key] {
			t.Errorf("created graph ACK repeats %s/%s instead of distinct requested nodes", key[0], key[1])
			continue
		}
		seen[key] = true
		rows := 0
		for _, row := range created {
			if row.Table == "graph_nodes" && createProofText(row.Body["kind"]) == key[0] && createProofText(row.Body["id"]) == key[1] {
				rows++
			}
		}
		if rows != 1 {
			t.Errorf("the answer names created node %s/%s, which has %d new stored rows, want exactly one", key[0], key[1], rows)
		}
	}
}

func createProofBeforePlanReview(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
	t.Helper()
	input := request.Body.(apigoing.GoingReviewInputForTest)
	run := request.Path["id"]
	var step int
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select coalesce(max(step), 0) + 1 from (
			select step from going_run_steps where run_id = $1::uuid
			union all select step from going_plans where run_id = $1::uuid
			union all select step from going_plan_landings where run_id = $1::uuid
		) prior`, run).Scan(&step); err != nil {
		t.Fatal(err)
	}
	return func(t *testing.T, first *httptest.ResponseRecorder, created []createProofRow, _ []createProofEvent) {
		t.Helper()
		answer := createProofAnswer(t, first)
		if answer["run"] != run {
			t.Errorf("plan review ACK names run %v, want captured run %s", answer["run"], run)
		}
		var decisions []createProofRow
		for _, row := range created {
			if row.Table == "going_run_steps" {
				decisions = append(decisions, row)
			}
		}
		if len(decisions) != 1 {
			t.Errorf("one plan review created %d decision steps, want exactly one", len(decisions))
			return
		}
		decision := decisions[0].Body
		want := map[string]any{"run_id": run, "step": step, "kind": "person", "body": map[string]any{"plan": input.Plan, "decision": input.Decision}, "note": ""}
		raw, err := json.Marshal(decision)
		if err != nil {
			t.Fatal(err)
		}
		for _, problem := range createProofEventFields("", "", want).Payload(raw) {
			t.Error("plan review decision step: " + problem)
		}
	}
}
