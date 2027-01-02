package goingplan

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

type callWorld struct {
	catalogue goingapi.Catalogue
	records   map[string]string
	tags      map[string]string
	reads     []string
}

func newCallWorld(t *testing.T) *callWorld {
	t.Helper()
	edit := goingapi.Operation{
		Name: "PATCH /api/v2/comments/{id}", Method: http.MethodPatch, Pattern: "/api/v2/comments/{id}", Group: "comments",
		Body:  json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"body":{"type":"string","minLength":1}}}`),
		Since: goingapi.Since{Read: "GET /api/v2/comments/{id}", Members: []string{"body"}, Match: true},
		Undo:  goingapi.Undo{Method: http.MethodPatch, Pattern: "/api/v2/comments/{id}", Earlier: []string{"body"}},
	}
	post := goingapi.Operation{
		Name: "POST /api/v2/issues/{key}/comments", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments", Group: "issues",
		Body: json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"string"}}}`),
	}
	send := goingapi.Operation{
		Name: "POST /api/v2/agents/{session_id}/messages", Method: http.MethodPost, Pattern: "/api/v2/agents/{session_id}/messages",
		Group: "agents", Body: json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"},"meta":{"type":"object"},"blocked_by":{"type":"array","items":{"type":"string"}}}}`),
	}
	reads := []goingapi.Operation{
		{Name: "GET /api/v2/comments/{id}", Method: http.MethodGet, Pattern: "/api/v2/comments/{id}", Group: "comments"},
		{Name: "GET /api/v2/issues/{key}", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}", Group: "issues"},
		{Name: "GET /api/v2/issues/{key}/comments", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}/comments", Group: "issues"},
	}
	catalogue, err := goingapi.New(append([]goingapi.Operation{edit, post, send}, reads...), nil, nil)
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	return &callWorld{catalogue: catalogue, records: map[string]string{
		"/api/v2/comments/c1":   `{"id":"c1","body":"Old words."}`,
		"/api/v2/issues/DEMO-1": `{"key":"DEMO-1"}`,
	}, tags: map[string]string{"/api/v2/comments/c1": `"v1"`, "/api/v2/issues/DEMO-1": `"i1"`}}
}

func (w *callWorld) lookups() Lookups {
	return Lookups{
		Person: Holder{Kind: "user", ID: "alice@d.example"}, Catalogue: &w.catalogue,
		ListOf: question.ListOf, ReadList: question.ReadList[map[string]any], FindListed: question.FindListed[map[string]any],
		Get: func(_ context.Context, target string) (int, json.RawMessage, string, error) {
			w.reads = append(w.reads, target)
			record, held := w.records[target]
			if !held {
				return http.StatusNotFound, json.RawMessage(`{"code":"NOT_FOUND"}`), "", nil
			}
			return http.StatusOK, json.RawMessage(record), w.tags[target], nil
		},
	}
}

func callRow(t *testing.T, number int, raw string) Row {
	t.Helper()
	return Row{Number: number, Tool: agentwire.ToolDispatch, Arguments: json.RawMessage(raw)}
}

func TestACallRowShowsWhatItsRouteDeclaresAndRunsAsItWasShown(t *testing.T) {
	t.Parallel()
	world := newCallWorld(t)
	ctx := context.Background()
	row := callRow(t, 0, `{"method":"PATCH","path":"/api/v2/comments/c1","body":{"body":"New words."}}`)
	shown, err := Observe(ctx, world.lookups(), row)
	if err != nil {
		t.Fatalf("observe the row: %v", err)
	}
	if !shown.Undoable || strings.Join(shown.Editable, ",") != "body" || shown.Item != "/api/v2/comments/c1" {
		t.Fatalf("the row shows undoable=%t editable=%v item=%q, want its route's declaration", shown.Undoable, shown.Editable, shown.Item)
	}
	if !SameValue(shown.Before, json.RawMessage(`{"body":"Old words."}`)) || !SameValue(shown.After, json.RawMessage(`{"body":"New words."}`)) {
		t.Fatalf("the row shows %s then %s, want the comment's words before and after", shown.Before, shown.After)
	}
	if shown.Tag != `"v1"` {
		t.Errorf("the row holds the ETag %q, want the one its Since read answered", shown.Tag)
	}
	row.Observation = shown
	calls, err := Translate(ctx, world.lookups(), row)
	if err != nil || len(calls) != 1 || calls[0].Method != http.MethodPatch || calls[0].Path != "/api/v2/comments/c1" ||
		!SameValue(calls[0].Body, json.RawMessage(`{"body":"New words."}`)) {
		t.Fatalf("the row sends %+v (%v), want the call it showed", calls, err)
	}
	plan := Plan{Number: 1, Rows: []Row{row}}
	if !SameSinceShown(nil, row, shown, plan, nil) {
		t.Error("a record that held still reads as moved")
	}
	world.records["/api/v2/comments/c1"] = `{"id":"c1","body":"Someone else's words."}`
	moved, err := Observe(ctx, world.lookups(), row)
	if err != nil {
		t.Fatalf("observe the moved record: %v", err)
	}
	if SameSinceShown(nil, row, moved, plan, nil) {
		t.Error("a record another writer changed after it was shown reads as unchanged")
	}
	effect, err := CallEffect(world.lookups(), row, http.StatusOK, json.RawMessage(`{"id":"c1"}`))
	if err != nil || effect.Undo == nil {
		t.Fatalf("the landing records %+v (%v), want the call that takes it back", effect, err)
	}
	if effect.Undo.Method != http.MethodPatch || effect.Undo.Path != "/api/v2/comments/c1" || effect.Undo.Body["body"] != "Old words." {
		t.Errorf("the undo is %+v, want the comment's earlier words written back", *effect.Undo)
	}
	world.records["/api/v2/comments/c1"], world.tags["/api/v2/comments/c1"] = `{"id":"c1","body":"New words."}`, `"v2"`
	if read, err := ReadUndo(ctx, world.lookups(), effect); err != nil || !read.Stands || read.Tag != `"v2"` {
		t.Errorf("the Undo of a comment that still holds the row's words stands=%t under %q (%v), want it to stand under the ETag it read", read.Stands, read.Tag, err)
	}
	world.records["/api/v2/comments/c1"] = `{"id":"c1","body":"Later words."}`
	if read, err := ReadUndo(ctx, world.lookups(), effect); err != nil || read.Stands {
		t.Errorf("the Undo would write over words another writer put in after the row (%v)", err)
	}
	delete(world.records, "/api/v2/comments/c1")
	if _, err := ReadUndo(ctx, world.lookups(), effect); err == nil {
		t.Error("the Undo of a comment the person can no longer read was offered")
	}
}

func TestACallRowIsRefusedWhereItsRouteOrTargetSaysSo(t *testing.T) {
	t.Parallel()
	world := newCallWorld(t)
	ctx := context.Background()
	for _, tc := range []struct{ name, call, refused string }{
		{"a path no route serves", `{"method":"POST","path":"/api/v2/rockets","body":{}}`, "is no operation of this Dispatch"},
		{"a body its schema refuses", `{"method":"PATCH","path":"/api/v2/comments/c1","body":{"body":""}}`, "body.body holds at least 1 characters"},
		{"a target the person cannot read", `{"method":"PATCH","path":"/api/v2/comments/hidden","body":{"body":"x"}}`, "not available to this person"},
		{"a target under a record the person cannot read", `{"method":"POST","path":"/api/v2/issues/HIDDEN-1/comments","body":{"body":"x"}}`, "not available to this person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Observe(ctx, world.lookups(), callRow(t, 0, tc.call))
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Fatalf("observed with %v, want a refusal naming %q", err, tc.refused)
			}
			if _, words := RefusalText(err); !words {
				t.Errorf("the refusal %q is not Dispatch's own words", err)
			}
		})
	}
	reads := len(world.reads)
	if _, err := Observe(ctx, world.lookups(), callRow(t, 0, `{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":{"body":"x"}}`)); err != nil {
		t.Fatalf("a comment on a readable issue was refused: %v", err)
	}
	if len(world.reads) != reads+1 || world.reads[reads] != "/api/v2/issues/DEMO-1" {
		t.Errorf("the plan read %v to see the target, want the nearest read the catalogue offers", world.reads[reads:])
	}
}

func TestAReviewEditsOnlyTheValuesItsRouteSchemaTypes(t *testing.T) {
	t.Parallel()
	world := newCallWorld(t)
	ctx := context.Background()
	edit := callRow(t, 0, `{"method":"PATCH","path":"/api/v2/comments/c1","body":{"body":"New words."}}`)
	shown, err := Observe(ctx, world.lookups(), edit)
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	edit.Observation = shown
	edited, err := editRow(edit, map[string]json.RawMessage{"body": json.RawMessage(`"Better words."`)}, nil)
	if err != nil || !strings.Contains(string(edited.Arguments), "Better words.") {
		t.Fatalf("an editable member was not edited: %s (%v)", edited.Arguments, err)
	}
	send := callRow(t, 1, `{"method":"POST","path":"/api/v2/agents/s-1/messages","body":{"body":"Stop.","meta":{"from":"bar"},"blocked_by":["$0"]}}`)
	send.Needs = []int{0}
	if send.Observation, err = Observe(ctx, world.lookups(), send); err != nil {
		t.Fatalf("observe the send: %v", err)
	}
	if strings.Join(send.Editable, ",") != "body" {
		t.Errorf("the send lets the person edit %v, want only its typed member that names no earlier change", send.Editable)
	}
	if _, err := editRow(send, map[string]json.RawMessage{"session_id": json.RawMessage(`"s-2"`)}, nil); err == nil {
		t.Error("a review re-aimed an approved message at another agent")
	}
	if _, err := editRow(send, map[string]json.RawMessage{"meta": json.RawMessage(`{"from":"me"}`)}, nil); err == nil {
		t.Error("a review edited a member its route's schema gives no type a row's value can take")
	}
	if _, err := editRow(send, map[string]json.RawMessage{"blocked_by": json.RawMessage(`["s-3"]`)}, nil); err == nil {
		t.Error("a review edited a member that names an earlier change")
	}
	if edited, err := editRow(send, map[string]json.RawMessage{"body": json.RawMessage(`"Go."`)}, nil); err != nil || !strings.Contains(string(edited.Arguments), `"Go."`) {
		t.Errorf("a review could not edit the message its route's schema types: %s (%v)", edited.Arguments, err)
	}
}

// TestATextShapedLikeAReferenceIsItsOwnTextWhereItsRowNeedsNoSuchChange: a comment whose words are
// exactly "$5", on a row that needs no earlier change, is those words, as the approval sends them:
// the row shows "$5", not what a sixth change makes, and the person may edit it.
func TestATextShapedLikeAReferenceIsItsOwnTextWhereItsRowNeedsNoSuchChange(t *testing.T) {
	t.Parallel()
	world := newCallWorld(t)
	shown, err := Observe(context.Background(), world.lookups(), callRow(t, 0, `{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":{"body":"$5"}}`))
	if err != nil {
		t.Fatalf("observe: %v", err)
	}
	if strings.Join(shown.Editable, ",") != "body" || !strings.Contains(shown.Says, "$5") || strings.Contains(shown.Says, "what change") {
		t.Errorf("the comment whose words are $5 says %q and lets the person edit %v, want the words $5 and its body editable", shown.Says, shown.Editable)
	}
}

func TestACallRowNamesARecordAnEarlierChangeMakes(t *testing.T) {
	t.Parallel()
	post := agentwire.PlanChange{Tool: agentwire.ToolDispatch, Arguments: json.RawMessage(`{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":{"body":"x"}}`)}
	patch := json.RawMessage(`{"method":"PATCH","path":"/api/v2/comments/$0","body":{"body":"y"}}`)
	if _, err := checkCallInput(patch, []int{0}, []agentwire.PlanChange{post}); err != nil {
		t.Fatalf("a change of the record an earlier change makes was refused: %v", err)
	}
	if _, err := checkCallInput(patch, nil, []agentwire.PlanChange{post}); err == nil {
		t.Error("a change that names an earlier one it does not need was taken")
	}
	resolved, err := ResolveCreates(callRow(t, 1, string(patch)), map[int]string{0: "c9"})
	if err != nil || !strings.Contains(string(resolved.Arguments), `"/api/v2/comments/c9"`) {
		t.Fatalf("the made record's id did not reach the path: %s (%v)", resolved.Arguments, err)
	}
	if _, err := ResolveCreates(callRow(t, 1, string(patch)), map[int]string{}); err == nil {
		t.Error("a change whose earlier change made nothing was sent")
	}
}

func TestAReviewOfCallRowsReadsOnlyWhatItSawBeforeItsTransaction(t *testing.T) {
	t.Parallel()
	world := newCallWorld(t)
	ctx := context.Background()
	edit := callRow(t, 0, `{"method":"PATCH","path":"/api/v2/comments/c1","body":{"body":"New words."}}`)
	post := callRow(t, 1, `{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":{"body":"x"}}`)
	var err error
	for _, row := range []*Row{&edit, &post} {
		if row.Observation, err = Observe(ctx, world.lookups(), *row); err != nil {
			t.Fatalf("observe %s: %v", row.Arguments, err)
		}
		row.Editable, row.State = row.Observation.Editable, "waiting"
	}
	plan := Plan{Number: 1, State: "waiting", Rows: []Row{edit, post}}
	ticks := []Tick{{Row: 0, Tick: new(true), Values: map[string]json.RawMessage{"body": json.RawMessage(`"Better words."`)}}, {Row: 1, Tick: new(true)}}
	sights := Sights{}
	sights.SeeReview(ctx, world.lookups(), plan, ticks)
	if len(sights) != 3 {
		t.Fatalf("the review saw %d calls, want each row and the edited one", len(sights))
	}
	inside := world.lookups()
	inside.Sights = sights
	reads := len(world.reads)
	world.records["/api/v2/comments/c1"] = `{"id":"c1","body":"Moved after the sight."}`
	for _, row := range plan.Rows {
		if err := CheckVisibility(ctx, inside, row); err != nil {
			t.Errorf("a row the person saw is refused inside the transaction: %v", err)
		}
	}
	edited, err := editRow(edit, ticks[0].Values, nil)
	if err != nil {
		t.Fatalf("edit the row: %v", err)
	}
	if _, err := Observe(ctx, inside, edited); err != nil {
		t.Errorf("the edited row the review saw is refused inside the transaction: %v", err)
	}
	if len(world.reads) != reads {
		t.Errorf("the check inside the transaction read %v, want no read of its own", world.reads[reads:])
	}
	unseen := callRow(t, 2, `{"method":"PATCH","path":"/api/v2/comments/c1","body":{"body":"Unseen words."}}`)
	if _, err := Observe(ctx, inside, unseen); !errors.Is(err, ErrUnseen) {
		t.Errorf("a row the review did not see answered %v, want ErrUnseen", err)
	}
	if err := CheckVisibility(ctx, inside, unseen); !errors.Is(err, ErrUnseen) {
		t.Errorf("the visibility of a row the review did not see answered %v, want ErrUnseen", err)
	}
	hidden := callRow(t, 3, `{"method":"POST","path":"/api/v2/issues/HIDDEN-1/comments","body":{"body":"x"}}`)
	sights.See(ctx, world.lookups(), hidden)
	if err := CheckVisibility(ctx, inside, hidden); err == nil || errors.Is(err, ErrUnseen) {
		t.Errorf("a row whose record the person could not read answered %v inside the transaction, want the refusal its read gave", err)
	}
}

func TestACallRowsUndoTakesItsBodyFromTheMemberOfTheAnswerItsRouteNames(t *testing.T) {
	t.Parallel()
	edits := goingapi.Operation{
		Name: "POST /api/v2/artifacts/{id}/block-edits", Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/block-edits", Group: "artifacts",
		Body: json.RawMessage(`{"type":"object","properties":{"version":{"type":"integer"},"edits":{"type":"array"}}}`),
		Undo: goingapi.Undo{Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/block-edits", Answer: "undo"},
	}
	read := goingapi.Operation{Name: "GET /api/v2/artifacts/{id}", Method: http.MethodGet, Pattern: "/api/v2/artifacts/{id}", Group: "artifacts"}
	catalogue, err := goingapi.New([]goingapi.Operation{edits, read}, nil, nil)
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	lookups := Lookups{Person: Holder{Kind: "user", ID: "alice@d.example"}, Catalogue: &catalogue,
		Get: func(context.Context, string) (int, json.RawMessage, string, error) {
			return http.StatusOK, json.RawMessage(`{}`), "", nil
		}}
	row := callRow(t, 0, `{"method":"POST","path":"/api/v2/artifacts/a1/block-edits","body":{"version":3,"edits":[{"block":"b1","markdown":"New words."}]}}`)
	effect, err := CallEffect(lookups, row, http.StatusOK,
		json.RawMessage(`{"version":{"number":4},"undo":{"version":4,"edits":[{"block":"b9","markdown":"Old words."}]}}`))
	if err != nil || effect.Undo == nil {
		t.Fatalf("the landing records %+v (%v), want the call that takes it back", effect, err)
	}
	body, _ := json.Marshal(effect.Undo.Body)
	if effect.Undo.Method != http.MethodPost || effect.Undo.Path != "/api/v2/artifacts/a1/block-edits" || effect.Read != "/api/v2/artifacts/a1" ||
		!SameValue(body, json.RawMessage(`{"version":4,"edits":[{"block":"b9","markdown":"Old words."}]}`)) {
		t.Errorf("the undo is %+v read at %q, want the answer's undo sent back to the route", *effect.Undo, effect.Read)
	}
	for _, answer := range []string{`{"version":{"number":4}}`, `{"undo":null}`, `{"undo":"Old words."}`, `not json`} {
		if _, err := CallEffect(lookups, row, http.StatusOK, json.RawMessage(answer)); err == nil {
			t.Errorf("an answer %s with no undo object gave a landing with no error", answer)
		}
	}
	if _, err := goingapi.New([]goingapi.Operation{{Name: edits.Name, Method: edits.Method, Pattern: edits.Pattern,
		Undo: goingapi.Undo{Method: http.MethodPost, Pattern: edits.Pattern, Answer: "undo", Earlier: []string{"edits"}}}}, nil, nil); err == nil {
		t.Error("an Undo that takes its body from the answer and also names earlier members was taken")
	}
}

func TestTheUndoOfARecordARowMadeStandsOnlyWhileItHoldsWhatTheAnswerHeld(t *testing.T) {
	t.Parallel()
	post := goingapi.Operation{
		Name: "POST /api/v2/issues/{key}/comments", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments", Group: "issues",
		Body: json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"string"}}}`),
		Undo: goingapi.Undo{Method: http.MethodDelete, Pattern: "/api/v2/comments/{id}", Compare: []string{"body", "edited_at"}},
	}
	catalogue, err := goingapi.New([]goingapi.Operation{post,
		{Name: "GET /api/v2/comments/{id}", Method: http.MethodGet, Pattern: "/api/v2/comments/{id}", Group: "comments"},
		{Name: "GET /api/v2/issues/{key}", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}", Group: "issues"},
	}, nil, nil)
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	world := &callWorld{catalogue: catalogue, records: map[string]string{"/api/v2/issues/DEMO-1": `{"key":"DEMO-1"}`}, tags: map[string]string{}}
	row := callRow(t, 0, `{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":{"body":"Sent words. "}}`)
	row.Fields = []string{"body"}
	effect, err := CallEffect(world.lookups(), row, http.StatusCreated, json.RawMessage(`{"id":"c9","body":"Sent words.","edited_at":null}`))
	if err != nil || effect.Kind != "made" || effect.Undo == nil || effect.Undo.Path != "/api/v2/comments/c9" {
		t.Fatalf("the landing records %+v (%v), want the made comment and the call that deletes it", effect, err)
	}
	if effect.Read != "/api/v2/comments/c9" || strings.Join(effect.Compare, ",") != "body,edited_at" {
		t.Fatalf("the Undo reads %q and compares %v, want the comment's own read with its body and its edit time", effect.Read, effect.Compare)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name, record string
		stands       bool
	}{
		{"as the answer held it", `{"id":"c9","body":"Sent words.","edited_at":null}`, true},
		{"with new words", `{"id":"c9","body":"Other words.","edited_at":"2026-12-31T09:00:00Z"}`, false},
		{"edited with the same words", `{"id":"c9","body":"Sent words.","edited_at":"2026-12-31T09:00:00Z"}`, false},
		{"deleted", `{"id":"c9","body":"","edited_at":null,"deleted_at":"2026-12-31T09:00:00Z"}`, false},
	} {
		world.records["/api/v2/comments/c9"] = tc.record
		if read, err := ReadUndo(ctx, world.lookups(), effect); err != nil || read.Stands != tc.stands {
			t.Errorf("the Undo of the comment %s stands=%t (%v), want %t", tc.name, read.Stands, err, tc.stands)
		}
	}
}

func TestTheUndoOfAPostThatHoldsASuggestionRejectsItWhileNobodyDecidedIt(t *testing.T) {
	t.Parallel()
	reject := goingapi.Undo{Method: http.MethodPut, Pattern: "/api/v2/comments/{id}/state", Body: map[string]any{"state": "rejected"},
		Compare: []string{"body", "edited_at", "suggestion"}}
	post := goingapi.Operation{
		Name: "POST /api/v2/issues/{key}/comments", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments", Group: "issues",
		Body: json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"string"},"suggestion":{"type":["object","null"]}}}`),
		Undo: goingapi.Undo{Method: http.MethodDelete, Pattern: "/api/v2/comments/{id}", Compare: []string{"body", "edited_at"},
			Held: map[string]goingapi.Undo{"suggestion": reject}},
	}
	catalogue, err := goingapi.New([]goingapi.Operation{post,
		{Name: "GET /api/v2/comments/{id}", Method: http.MethodGet, Pattern: "/api/v2/comments/{id}", Group: "comments"},
		{Name: "GET /api/v2/issues/{key}", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}", Group: "issues"},
	}, nil, nil)
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	if mounts := catalogue.Mounts(); !mounts[[2]string{reject.Method, reject.Pattern}] {
		t.Errorf("the catalogue mounts %v, want the call that rejects a suggestion among the writes the bar sends", mounts)
	}
	world := &callWorld{catalogue: catalogue, records: map[string]string{"/api/v2/issues/DEMO-1": `{"key":"DEMO-1"}`}, tags: map[string]string{}}
	answer := json.RawMessage(`{"id":"c9","body":"Use the new map.","edited_at":null,"suggestion":{"replace_with":"New map.","accepted":null},"resolved_by":null}`)
	for _, tc := range []struct {
		name, body, method, path, compare string
		undo                              map[string]any
	}{
		{"a suggestion", `{"body":"Use the new map.","suggestion":{"replace_with":"New map."}}`,
			http.MethodPut, "/api/v2/comments/c9/state", "body,edited_at,suggestion", map[string]any{"state": "rejected"}},
		{"a plain comment", `{"body":"Use the new map."}`, http.MethodDelete, "/api/v2/comments/c9", "body,edited_at", nil},
		{"a null suggestion", `{"body":"Use the new map.","suggestion":null}`, http.MethodDelete, "/api/v2/comments/c9", "body,edited_at", nil},
	} {
		row := callRow(t, 0, `{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":`+tc.body+`}`)
		row.Fields = []string{"body"}
		effect, err := CallEffect(world.lookups(), row, http.StatusCreated, answer)
		if err != nil || effect.Undo == nil || effect.Undo.Method != tc.method || effect.Undo.Path != tc.path ||
			!reflect.DeepEqual(effect.Undo.Body, tc.undo) {
			t.Fatalf("the Undo of %s is %+v (%v), want %s %s with the body %v", tc.name, effect.Undo, err, tc.method, tc.path, tc.undo)
		}
		if effect.Read != "/api/v2/comments/c9" || strings.Join(effect.Compare, ",") != tc.compare {
			t.Fatalf("the Undo of %s reads %q and compares %v, want the comment's own read and %s", tc.name, effect.Read, effect.Compare, tc.compare)
		}
	}
	row := callRow(t, 0, `{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":{"body":"Use the new map.","suggestion":{"replace_with":"New map."}}}`)
	row.Fields = []string{"body", "suggestion"}
	effect, err := CallEffect(world.lookups(), row, http.StatusCreated, answer)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name, record string
		stands       bool
	}{
		{"open", `{"id":"c9","body":"Use the new map.","edited_at":null,"suggestion":{"replace_with":"New map.","accepted":null},"resolved":false}`, true},
		{"resolved and undecided", `{"id":"c9","body":"Use the new map.","edited_at":null,"suggestion":{"replace_with":"New map.","accepted":null},"resolved":true}`, true},
		{"accepted", `{"id":"c9","body":"Use the new map.","edited_at":null,"suggestion":{"replace_with":"New map.","accepted":true},"resolved_by":{"kind":"user","id":"bob@d.example"}}`, false},
		{"rejected", `{"id":"c9","body":"Use the new map.","edited_at":null,"suggestion":{"replace_with":"New map.","accepted":false}}`, false},
	} {
		world.records["/api/v2/comments/c9"] = tc.record
		read, err := ReadUndo(ctx, world.lookups(), effect)
		if err != nil || read.Stands != tc.stands {
			t.Errorf("the Undo of a suggestion %s stands=%t (%v), want %t", tc.name, read.Stands, err, tc.stands)
		}
		if !tc.stands && string(read.Record["suggestion"]) == "" {
			t.Errorf("the read of a suggestion %s answers no record %v, so the card cannot say who decided it", tc.name, read.Record)
		}
	}
	for _, tc := range []struct {
		name string
		undo goingapi.Undo
	}{
		{"beside no Undo of the route's own", goingapi.Undo{Held: map[string]goingapi.Undo{"suggestion": reject}}},
		{"that names Undos of its own", goingapi.Undo{Method: http.MethodDelete, Pattern: "/api/v2/comments/{id}",
			Held: map[string]goingapi.Undo{"suggestion": {Method: reject.Method, Pattern: reject.Pattern, Held: map[string]goingapi.Undo{"anchor": reject}}}}},
		{"that states no call", goingapi.Undo{Method: http.MethodDelete, Pattern: "/api/v2/comments/{id}",
			Held: map[string]goingapi.Undo{"suggestion": {Compare: []string{"body"}}}}},
	} {
		bad := post
		bad.Undo = tc.undo
		if _, err := goingapi.New([]goingapi.Operation{bad}, nil, nil); err == nil || !strings.Contains(err.Error(), "Undo") {
			t.Errorf("an Undo named for a held member %s was taken (%v)", tc.name, err)
		}
	}
	if _, err := goingapi.New([]goingapi.Operation{post}, nil, nil); err != nil {
		t.Errorf("the control: the post alone, with its held Undo, was refused: %v", err)
	}
}

func TestAReviewEditsTheQueryValueOfACallRow(t *testing.T) {
	t.Parallel()
	row := Row{Tool: agentwire.ToolDispatch, Editable: []string{"include", "limit", "exact"},
		Arguments: json.RawMessage(`{"method":"POST","path":"/api/v2/projects/DEMO/searches","query":{"limit":"5"},"body":{"limit":3}}`),
		Values: []goingapi.Value{
			{In: "query", Name: "include", Type: "string", Editable: true},
			{In: "query", Name: "limit", Type: "integer", Editable: true},
			{In: "query", Name: "exact", Type: "boolean", Editable: true},
		}}
	edited, err := editCall(row, map[string]json.RawMessage{
		"include": json.RawMessage(`"blocks"`), "limit": json.RawMessage(`7`), "exact": json.RawMessage(`false`)})
	if err != nil {
		t.Fatalf("edit the query: %v", err)
	}
	call, err := goingapi.ParseCall(edited.Arguments)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(call.Query["include"], goingapi.QueryValues{"blocks"}) || !slices.Equal(call.Query["limit"], goingapi.QueryValues{"7"}) || !slices.Equal(call.Query["exact"], goingapi.QueryValues{"false"}) {
		t.Errorf("the edited call sends the query %v, want include blocks, limit 7 and exact false", call.Query)
	}
	if limit, _ := call.Body["limit"].(json.Number); limit.String() != "3" {
		t.Errorf("the body member that shares the query key's name became %v, want it kept at 3", call.Body["limit"])
	}
	if _, err := editCall(row, map[string]json.RawMessage{"include": json.RawMessage(`{"kind":"blocks"}`)}); err == nil {
		t.Error("a review put a record in a query value")
	}
	shadowed := Row{Tool: agentwire.ToolDispatch, Editable: []string{"title"},
		Arguments: json.RawMessage(`{"method":"POST","path":"/api/v2/projects/DEMO/searches","query":{"title":"Old"},"body":{"title":"Old"}}`),
		Values: []goingapi.Value{
			{In: "body", Name: "title", Type: "string", Editable: true},
			{In: "query", Name: "title", Type: "string"},
		}}
	if edited, err = editCall(shadowed, map[string]json.RawMessage{"title": json.RawMessage(`"New"`)}); err != nil {
		t.Fatalf("edit a body member a query key shares its name with: %v", err)
	}
	if call, err = goingapi.ParseCall(edited.Arguments); err != nil || call.Body["title"] != "New" || !slices.Equal(call.Query["title"], goingapi.QueryValues{"Old"}) {
		t.Errorf("an edit of the body member title sends body %v and query %v (%v), want the body changed and the query kept", call.Body, call.Query, err)
	}
}

func TestTheUndoOfARecordMadeUnderARecordOfTheSameNameTakesBackTheMadeRecord(t *testing.T) {
	t.Parallel()
	post := goingapi.Operation{
		Name: "POST /api/v2/artifacts/{id}/comments", Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/comments", Group: "artifacts",
		Body: json.RawMessage(`{"type":"object","required":["body"],"properties":{"body":{"type":"string"}}}`),
		Undo: goingapi.Undo{Method: http.MethodDelete, Pattern: "/api/v2/comments/{id}", Compare: []string{"body"}},
	}
	reads := []goingapi.Operation{
		{Name: "GET /api/v2/comments/{id}", Method: http.MethodGet, Pattern: "/api/v2/comments/{id}", Group: "comments"},
		{Name: "GET /api/v2/artifacts/{id}/comments", Method: http.MethodGet, Pattern: "/api/v2/artifacts/{id}/comments", Group: "artifacts"},
	}
	catalogue, err := goingapi.New(append([]goingapi.Operation{post}, reads...), nil, nil)
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	lookups := Lookups{Person: Holder{Kind: "user", ID: "alice@d.example"}, Catalogue: &catalogue,
		Get: func(context.Context, string) (int, json.RawMessage, string, error) {
			return http.StatusNotFound, nil, "", nil
		}}
	row := callRow(t, 0, `{"method":"POST","path":"/api/v2/artifacts/a1/comments","body":{"body":"The ferry is late."}}`)
	effect, err := CallEffect(lookups, row, http.StatusCreated, json.RawMessage(`{"id":"c9","body":"The ferry is late."}`))
	if err != nil || effect.Undo == nil {
		t.Fatalf("the landing records %+v (%v), want the call that takes the comment back", effect, err)
	}
	if effect.Item != "c9" || effect.Undo.Path != "/api/v2/comments/c9" || effect.Read != "/api/v2/comments/c9" {
		t.Errorf("the landing names %q, takes it back with %s %s and reads %q, want the comment c9 it made, not the document a1 it was made under",
			effect.Item, effect.Undo.Method, effect.Undo.Path, effect.Read)
	}
}

// TestAReviewRowSendsTheVersionItsPersonApprovedUnderAKeyThatNamesIt: a review row shows the
// version its Since read holds, as a value its person cannot change. The write sends the version
// that the approved row showed, whatever the read holds by then, and a row that showed none sends
// nothing and waits again. The request key names the version sent, and a row that sends nothing
// beside its arguments keeps the key of its arguments alone.
func TestAReviewRowSendsTheVersionItsPersonApprovedUnderAKeyThatNamesIt(t *testing.T) {
	t.Parallel()
	read := goingapi.Operation{Name: "GET /api/v2/artifacts/{id}", Method: http.MethodGet, Pattern: "/api/v2/artifacts/{id}"}
	review := goingapi.Operation{
		Name: "POST /api/v2/artifacts/{id}/reviews", Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/reviews",
		Words: map[string]string{"id": "document", "version": "version"}, Keyed: true,
		Body: json.RawMessage(`{"type":"object","additionalProperties":false,"required":["state"],` +
			`"properties":{"state":{"type":"string"},"version":{"type":"integer"}}}`),
		Since: goingapi.Since{Read: "GET /api/v2/artifacts/{id}", Members: []string{"approval.review_version"},
			Sends: map[string]string{"version": "approval.review_version"}},
	}
	catalogue, err := goingapi.New([]goingapi.Operation{read, review}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	latest := `{"id":"A1","approval":{"state":"awaiting","review_version":2}}`
	lookups := Lookups{Catalogue: &catalogue, Get: func(_ context.Context, target string) (int, json.RawMessage, string, error) {
		if target != "/api/v2/artifacts/A1" {
			return http.StatusNotFound, nil, "", nil
		}
		return http.StatusOK, json.RawMessage(latest), "", nil
	}}
	row := callRow(t, 0, `{"method":"POST","path":"/api/v2/artifacts/A1/reviews","body":{"state":"approved"}}`)
	shown, err := Observe(t.Context(), lookups, row)
	if err != nil {
		t.Fatalf("observe the review row: %v", err)
	}
	if !SameValue(shown.Before, json.RawMessage(`{"approval.review_version":2}`)) || !strings.Contains(shown.Says, "version 2") ||
		slices.Contains(shown.Editable, "version") {
		t.Fatalf("the review row shows %s and says %q, editable %v; want version 2, which its person cannot change", shown.Before, shown.Says, shown.Editable)
	}
	approved := row
	approved.Observation = shown
	latest = `{"id":"A1","approval":{"state":"awaiting","review_version":3}}`
	calls, err := Translate(t.Context(), lookups, approved)
	if err != nil || len(calls) != 1 || !SameValue(calls[0].Body, json.RawMessage(`{"state":"approved","version":2}`)) {
		t.Fatalf("the approved review row sends %+v (%v), want the version 2 that its person approved", calls, err)
	}
	moved := approved
	moved.Observation, err = Observe(t.Context(), lookups, row)
	if err != nil {
		t.Fatal(err)
	}
	if key, again := CallKey("run", 1, approved), CallKey("run", 1, approved); key != again || key == CallKey("run", 1, moved) {
		t.Errorf("the keys of the row approved at version 2, twice, and at version 3 are %s, %s and %s; want the two the same and the third apart",
			key, again, CallKey("run", 1, moved))
	}
	plain := callRow(t, 0, `{"method":"POST","path":"/api/v2/artifacts/A1/reviews","body":{"state":"approved"}}`)
	digest := sha256.Sum256(plain.Arguments)
	if key := CallKey("run", 1, plain); key != "going.run.1.0."+hex.EncodeToString(digest[:8]) {
		t.Errorf("a row that sends nothing beside its arguments has the key %s, want the key of its arguments alone", key)
	}
	unsaved := approved
	unsaved.Before = json.RawMessage(`{"approval.review_version":null}`)
	if _, err := Translate(t.Context(), lookups, unsaved); !errors.Is(err, ErrNothingShown) {
		t.Errorf("a review row that showed no version translated with %v, want ErrNothingShown", err)
	}
}

func TestAWriteThatSetsAMemberOnceIsOfferedOnlyOverARecordThatHoldsNoOtherValue(t *testing.T) {
	t.Parallel()
	const sent, other = "9f2e1c0a9f2e1c0a9f2e1c0a9f2e1c0a9f2e1c0a", "1111111111111111111111111111111111111111"
	for _, tc := range []struct {
		name, items string
		paged       bool
		refused     string
	}{
		{"a record with no commit", `{"id":"a1","role":"acceptance","start_commit":null,"end_commit":null}`, false, ""},
		{"a record with the commit sent", `{"id":"a1","role":"acceptance","end_commit":"` + sent + `"}`, false, ""},
		{"a record with another start commit alone", `{"id":"a1","role":"acceptance","start_commit":"` + other + `","end_commit":null}`, false, ""},
		{"a record with another commit", `{"id":"a1","role":"acceptance","end_commit":"` + other + `"}`, false, "it already records accepted commit"},
		{"an id that no record has", `{"id":"a2","role":"acceptance","end_commit":null}`, false, "the target does not exist"},
		{"a record past the pages read", `{"id":"a2","role":"acceptance","end_commit":null}`, true, "it cannot read whether"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			list := goingapi.Operation{Name: "GET /api/v2/issues/{key}/steps", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}/steps", Group: "issues",
				Of: "/api/v2/issues/{key}/steps/{id}", Noun: "step run", Label: "role"}
			if tc.paged {
				list.Query = []goingapi.Parameter{{Name: "limit"}, {Name: "offset"}}
			}
			catalogue, err := goingapi.New([]goingapi.Operation{list,
				{Name: "GET /api/v2/issues/{key}", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}", Group: "issues"},
				{Name: "PUT /api/v2/issues/{key}/steps/{id}/commit-set", Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/steps/{id}/commit-set", Group: "issues",
					Once: true, Picks: map[string]any{"role": "acceptance"}, Words: map[string]string{"end_commit": "accepted commit"},
					Body: json.RawMessage(`{"type":"object","properties":{"role":{"type":"string"},"start_commit":{"type":["string","null"]},"end_commit":{"type":["string","null"]}}}`)},
			}, nil, nil)
			if err != nil {
				t.Fatalf("build the catalogue: %v", err)
			}
			lookups := Lookups{Person: Holder{Kind: "user", ID: "alice@d.example"}, Catalogue: &catalogue,
				ListOf: question.ListOf, ReadList: question.ReadList[map[string]any], FindListed: question.FindListed[map[string]any],
				Get: func(_ context.Context, target string) (int, json.RawMessage, string, error) {
					switch path, _, _ := strings.Cut(target, "?"); path {
					case "/api/v2/issues/DEMO-1":
						return http.StatusOK, json.RawMessage(`{"key":"DEMO-1"}`), "", nil
					case "/api/v2/issues/DEMO-1/steps":
						return http.StatusOK, json.RawMessage(`{"items":[` + tc.items + `]}`), "", nil
					}
					return http.StatusNotFound, json.RawMessage(`{"code":"NOT_FOUND"}`), "", nil
				}}
			shown, err := Observe(context.Background(), lookups,
				callRow(t, 0, `{"method":"PUT","path":"/api/v2/issues/DEMO-1/steps/a1/commit-set","body":{"role":"acceptance","end_commit":"`+sent+`"}}`))
			switch {
			case tc.refused == "" && err != nil:
				t.Fatalf("the row is refused: %v", err)
			case tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)):
				t.Fatalf("the row shows %s with %v, want it refused with %q", shown.Before, err, tc.refused)
			}
		})
	}
}
