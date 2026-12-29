//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func init() { addTourSteps("edit-ops", comparedAlone(editOpTourSteps)) }

const editedTourSpec = "A spec to edit.\n\n" +
	"| Way | Where |\n| --- | --- |\n| West | The quick brown fox |\n| East | The lazy dog |\n| North | Nothing yet |\n\n" +
	":::callout{#way kind=\"note\" title=\"The way\"}\nIt goes west.\n:::\n\nThe last words.\n"

// editOpTourSteps send each edit operation but an insert and a delete of a block, on /api/v2 and, in
// its Setup, on /api/v1: with no anchor in the document, with an open question and comment anchored in
// what it changes, and with both settled. So a difference says whether the operation or the anchor
// makes it. Each with anchors is sent again with a precondition on the document's content: such an
// edit is checked and written another way (docs.ApplyOps). Then one edit names each member of an edit
// that these leave out.
func editOpTourSteps() []tourStep {
	type operation struct {
		name    string
		op      func(table string) map[string]any
		removes bool
		summary string
	}
	operations := []operation{
		{name: "a cell reworded", op: func(string) map[string]any { return map[string]any{"op": "replace", "find": "lazy", "with": "sleepy"} }},
		{name: "a row taken out", removes: true, op: func(table string) map[string]any {
			return map[string]any{"op": "delete_row", "block": table, "index": 1}
		}},
		{name: "a column taken out", removes: true, op: func(table string) map[string]any {
			return map[string]any{"op": "delete_column", "block": table, "index": 1}
		}},
		{name: "a block moved", op: func(string) map[string]any {
			return map[string]any{"op": "move", "block": "way", "after": "The last words."}
		}},
		{name: "a block given another type", op: func(string) map[string]any {
			return map[string]any{"op": "retype", "block": "way", "type": "requirement"}
		}},
	}
	members := []operation{
		{name: "a line inserted before a block", op: func(string) map[string]any {
			return map[string]any{"op": "insert", "before": "block:way", "markdown": "A line before the callout."}
		}},
		{name: "a line inserted into a block", op: func(string) map[string]any {
			return map[string]any{"op": "insert", "into": "block:way", "markdown": "Then it turns north."}
		}},
		{name: "the second of three like words replaced", op: func(string) map[string]any {
			return map[string]any{"op": "replace", "find": "The", "with": "That", "occurrence": 1}
		}},
		{name: "a block given other attributes", op: func(string) map[string]any {
			return map[string]any{"op": "retype", "block": "way", "type": "callout", "attributes": map[string]any{"kind": "note", "title": "The way back"}}
		}},
		{name: "a cell reworded in a version with a summary", summary: "The dog sleeps.", op: func(string) map[string]any {
			return map[string]any{"op": "replace", "find": "lazy", "with": "sleepy"}
		}},
	}
	step := func(operation operation, anchors string, conditional bool) tourStep {
		name, status := operation.name, http.StatusOK
		if anchors != "" {
			name += " " + anchors
		}
		if conditional {
			name += " at a token of the document"
		}
		if operation.removes && anchors == "with open anchors" {
			status = http.StatusBadRequest
		}
		body := func(t *testing.T, tour *routeTour) (document string, body map[string]any) {
			t.Helper()
			document, table := editedTourDocument(t, tour, anchors)
			body = map[string]any{"ops": []map[string]any{operation.op(table)}}
			if operation.summary != "" {
				body["summary"] = operation.summary
			}
			if conditional {
				body["precondition"] = map[string]any{"document": readDocumentPrecondition(t, tour.handler, document).Token}
			}
			return document, body
		}
		return tourStep{
			Method: http.MethodPost, Pattern: "/artifacts/{id}/edits", Name: name, Status: status,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				t.Helper()
				older, sent := body(t, tour)
				outsidePerson("alice").must(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+older+"/edits", sent, status)
				document, sent := body(t, tour)
				return tourRequest{Path: map[string]string{"id": document}, Body: sent, As: tourPerson("alice")}
			},
		}
	}
	var steps []tourStep
	for _, operation := range operations {
		steps = append(steps, step(operation, "", false))
		for _, anchors := range []string{"with open anchors", "with settled anchors"} {
			steps = append(steps, step(operation, anchors, false), step(operation, anchors, true))
		}
	}
	for _, operation := range members {
		steps = append(steps, step(operation, "", false))
	}
	return steps
}

// editedTourDocument answers a spec that holds editedTourSpec, and its table's block.
func editedTourDocument(t *testing.T, tour *routeTour, anchors string) (document, table string) {
	t.Helper()
	alice, session := outsidePerson("alice"), outsideSession(tourSession)
	issue := createOutsideIssue(t, tour.handler, tour.project(t), "A spec whose blocks are edited", editedTourSpec)
	awaitSettled(t, tour.database, issue.Spec)
	if anchors != "" {
		on := func(quote string) map[string]any { return map[string]any{"artifact": "spec", "quote": quote} }
		var asks, comments []string
		for _, quote := range []string{"brown fox", "goes west"} {
			asked := session.must(t, tour.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks",
				map[string]any{"question": "Why " + quote + "?", "anchor": on(quote)}, http.StatusCreated)
			asks = append(asks, idOf(t, "the anchored question", asked))
		}
		for _, quote := range []string{"The quick", "lazy dog"} {
			written := alice.must(t, tour.handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments",
				map[string]any{"body": "Say more about " + quote + ".", "anchor": on(quote)}, http.StatusCreated)
			comments = append(comments, idOf(t, "the anchored comment", written))
		}
		if anchors == "with settled anchors" {
			for _, ask := range asks {
				tour.answer(t, ask, "As it stands.")
			}
			for _, comment := range comments {
				alice.must(t, tour.handler, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", map[string]any{}, http.StatusOK)
			}
		}
		awaitSettled(t, tour.database, issue.Spec)
	}
	for _, block := range outsideRead[[]model.ArtifactBlock](t, tour.handler, "/api/v1/artifacts/"+issue.Spec+"/blocks") {
		if block.Type == "table" {
			return issue.Spec, block.ID
		}
	}
	t.Fatalf("the spec %s holds no table", issue.Spec)
	return "", ""
}
