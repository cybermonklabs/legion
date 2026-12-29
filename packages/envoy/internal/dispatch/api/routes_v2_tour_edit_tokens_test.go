//go:build testhooks

package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("edit-tokens", comparedAlone(editTokenTourSteps)) }

const (
	heldTourQuestion   = ":::ask{#held-way}\nWhich way is still open?\n\n- North: By the hills.\n- South: By the sea.\n:::\n"
	closedTourQuestion = ":::ask{#closed-way}\nWhich way was chosen?\n\n- East: By the road.\n- West: By the river.\n:::\n"
)

// editTokenTourSteps send each edit operation, and each edit of a question's own block, with a
// precondition that still holds and with one that an edit since then ended, on /api/v2 and, in their
// Setup, on /api/v1. The document holds an open question and an answered one, so their settlement runs
// behind each edit.
func editTokenTourSteps() []tourStep {
	one := func(op map[string]any) func(string) map[string]any { return func(string) map[string]any { return op } }
	inTable := func(op string) func(string) map[string]any {
		return func(table string) map[string]any { return map[string]any{"op": op, "block": table, "index": 1} }
	}
	operations := []struct {
		name string
		op   func(table string) map[string]any
		// asked is whether the operation changes a question's block, which an agent may not take from a person.
		asked bool
	}{
		{name: "a line inserted", op: one(map[string]any{"op": "insert", "after": "end", "markdown": "A line of this edit."})},
		{name: "words replaced", op: one(map[string]any{"op": "replace", "find": "lazy", "with": "sleepy"})},
		{name: "a block deleted", op: one(map[string]any{"op": "delete", "block": "way"})},
		{name: "a block moved", op: one(map[string]any{"op": "move", "block": "way", "after": "The last words."})},
		{name: "a block given another type", op: one(map[string]any{"op": "retype", "block": "way", "type": "requirement"})},
		{name: "a row deleted", op: inTable("delete_row")},
		{name: "a column deleted", op: inTable("delete_column")},
		{name: "a question block inserted", asked: true, op: one(map[string]any{"op": "insert", "after": "end", "markdown": tourQuestionBlock})},
		{name: "an open question reworded", asked: true, op: one(map[string]any{"op": "replace", "find": "Which way is still open?", "with": "Which way stays open?"})},
		{name: "an open question's option reworded", asked: true, op: one(map[string]any{"op": "replace", "find": "By the hills.", "with": "Over the hills."})},
		{name: "an open question deleted", asked: true, op: one(map[string]any{"op": "delete", "block": "held-way"})},
		{name: "an answered question reworded", asked: true, op: one(map[string]any{"op": "replace", "find": "Which way was chosen?", "with": "Which way did we choose?"})},
		{name: "an answered question deleted", asked: true, op: one(map[string]any{"op": "delete", "block": "closed-way"})},
	}
	step := func(name, token string, stale, bySession bool, op func(table string) map[string]any) tourStep {
		name += " at " + token
		if stale {
			name += " that no longer holds"
		}
		status := http.StatusOK
		switch {
		case stale && token != "the count of deletes", bySession && strings.HasPrefix(name, "an answered question deleted"):
			status = http.StatusConflict
		case strings.HasPrefix(name, "an open question deleted"):
			status = http.StatusBadRequest
		}
		if bySession {
			name += ", by a session"
		}
		body := func(t *testing.T, tour *routeTour) (key, document string, body map[string]any) {
			t.Helper()
			key, document, table := askedTourDocument(t, tour)
			body = map[string]any{"ops": []map[string]any{op(table)}}
			switch token {
			case "the document's token":
				body["precondition"] = map[string]any{"document": readDocumentPrecondition(t, tour.handler, document).Token}
			case "each block's token":
				var blocks []map[string]any
				for _, block := range readDocumentPreconditionBlocks(t, tour.handler, document) {
					blocks = append(blocks, map[string]any{"id": block.ID, "token": block.Token})
				}
				body["precondition"] = map[string]any{"blocks": blocks}
			case "the count of deletes":
				body["delete_count"] = outsideRead[struct {
					DeleteCount int64 `json:"delete_count"`
				}](t, tour.handler, "/api/v1/artifacts/"+document+"/text").DeleteCount
			}
			if stale {
				for _, op := range []map[string]any{{"op": "replace", "find": "Nothing yet", "with": "Something now"}, {"op": "delete", "block": "note"}} {
					outsidePerson("bob").must(t, tour.handler, http.MethodPost, "/api/v2/artifacts/"+document+"/edits", map[string]any{"ops": []map[string]any{op}}, http.StatusOK)
				}
				awaitSettled(t, tour.database, document)
			}
			return key, document, body
		}
		return tourStep{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Name: name, Status: status,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				t.Helper()
				caller, as := outsidePerson("alice"), tourPerson("alice")
				if bySession {
					caller, as = outsideSession(tourSession), tourBearer("agent-token")
				}
				key, older, sent := body(t, tour)
				caller.must(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+older+"/edits", sent, status)
				awaitSettled(t, tour.database, older)
				outsidePerson("alice").must(t, tour.handler, http.MethodGet, "/api/v2/issues/"+key+"/asks?state=all", nil, http.StatusOK)
				_, document, sent := body(t, tour)
				if bySession {
					sent["actor"] = map[string]any{"kind": "session", "id": tourSession}
				}
				return tourRequest{Path: map[string]string{"id": document}, Body: sent, As: as}
			},
		}
	}
	var steps []tourStep
	for _, operation := range operations {
		for _, stale := range []bool{false, true} {
			steps = append(steps, step(operation.name, "the document's token", stale, false, operation.op))
			if operation.asked {
				steps = append(steps, step(operation.name, "the document's token", stale, true, operation.op))
			}
		}
	}
	for _, token := range []string{"each block's token", "the count of deletes"} {
		for _, stale := range []bool{false, true} {
			steps = append(steps,
				step("words of a paragraph replaced", token, stale, false, one(map[string]any{"op": "replace", "find": "The last words.", "with": "The very last words."})),
				step("an open question reworded", token, stale, false, operations[8].op))
		}
	}
	return steps
}

// askedTourDocument answers an issue, its spec, which holds a table, a callout, an answered question and
// an open one, and the table's block. The open one is asked in an edit of its own: of two questions
// asked at once, nothing tells whose id is whose.
func askedTourDocument(t *testing.T, tour *routeTour) (key, document, table string) {
	t.Helper()
	issue := createOutsideIssue(t, tour.handler, tour.project(t), "A spec with questions",
		editedTourSpec+"\n:::callout{#note kind=\"note\" title=\"A note\"}\nTo be deleted.\n:::\n\n"+closedTourQuestion)
	awaitSettled(t, tour.database, issue.Spec)
	tour.answer(t, outsideAskOfBlock(t, outsideAsksOf(t, tour.handler, issue.Key, "all"), "closed-way").ID, "By the river.")
	awaitSettled(t, tour.database, issue.Spec)
	outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v2/artifacts/"+issue.Spec+"/edits",
		map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": heldTourQuestion}}}, http.StatusOK)
	awaitSettled(t, tour.database, issue.Spec)
	for _, block := range outsideRead[[]model.ArtifactBlock](t, tour.handler, "/api/v1/artifacts/"+issue.Spec+"/blocks") {
		if block.Type == "table" {
			return issue.Key, issue.Spec, block.ID
		}
	}
	t.Fatalf("the spec %s holds no table", issue.Spec)
	return "", "", ""
}
