package goingapi

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestARowNamesWhatEachValueHoldsInAPersonsWords(t *testing.T) {
	t.Parallel()
	comment := Operation{
		Name: "POST /api/v2/issues/{key}/comments", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments",
		Description: "Comment on an issue, a quote of one of its documents, or an ask.", Row: "Comment on", Words: map[string]string{"body": "comment"},
		Body: json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"}}}`),
	}
	edit := Operation{
		Name: "POST /api/v2/artifacts/{id}/edits", Method: http.MethodPost, Pattern: "/api/v2/artifacts/{id}/edits",
		Description: "Apply a batch of quote- and block-anchored edit ops to a document.", Row: "Edit", Words: map[string]string{"ops": "change"}, Edits: EditOps,
		Body: json.RawMessage(`{"type":"object","properties":{"ops":{"type":"array","items":{"type":"object"}}}}`),
	}
	documents := Operation{
		Name: "GET /api/v2/issues/{key}/artifacts", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}/artifacts",
		Description: "List an issue's documents.", Of: "/api/v2/artifacts/{id}", Noun: "document", Label: "name",
	}
	catalogue, err := New([]Operation{comment, edit, documents}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	said := Said(comment, catalogue.Values(comment, Call{Method: http.MethodPost, Path: "/api/v2/issues/DEMO-1/comments",
		Body: map[string]any{"body": "It shipped."}}, map[string]string{"key": "DEMO-1"}))
	if want := "Comment on: issue DEMO-1; comment It shipped."; said != want {
		t.Errorf("the comment row says %q, want %q", said, want)
	}
	const sentence = "Column order is saved for each person."
	for op, want := range map[string]string{
		`{"op":"insert","after":"end","markdown":"` + sentence + `"}`:            "at the end: “" + sentence + "”",
		`{"op":"insert","before":"start","markdown":"` + sentence + `"}`:         "at the start: “" + sentence + "”",
		`{"op":"insert","after":"heading:Goals","markdown":"` + sentence + `"}`:  "after the heading “Goals”: “" + sentence + "”",
		`{"op":"replace","find":"Fast to read.","with":"` + sentence + `"}`:      "in place of “Fast to read.”: “" + sentence + "”",
		`{"op":"insert","after":"Fast to read.","markdown":"` + sentence + `"}`:  "after “Fast to read.”: “" + sentence + "”",
		`{"op":"insert","before":"Fast to read.","markdown":"` + sentence + `"}`: "before “Fast to read.”: “" + sentence + "”",
	} {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(op), &decoded); err != nil {
			t.Fatal(err)
		}
		values := catalogue.Values(edit, Call{Method: http.MethodPost, Path: "/api/v2/artifacts/a-spec/edits",
			Body: map[string]any{"ops": []any{decoded}}}, map[string]string{"id": "a-spec"})
		if len(values) != 2 || values[0].Label != "document" || values[1].Label != "change" || values[1].Shown != want {
			t.Errorf("the edit %s shows %+v; want the document, and the change as %q", op, values, want)
		}
	}
}

func TestAWriteThatMakesAnothersChangeNamesAWriteOfTheCatalogue(t *testing.T) {
	t.Parallel()
	change := Operation{Name: "PATCH /api/v2/issues/{key}", Method: http.MethodPatch, Pattern: "/api/v2/issues/{key}"}
	read := Operation{Name: "GET /api/v2/issues/{key}", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}"}
	for name, same := range map[string]string{"no operation": "PATCH /api/v2/issues/{id}", "a read": read.Name} {
		state := Operation{Name: "PUT /api/v2/issues/{key}/state", Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/state", Same: same}
		if _, err := New([]Operation{change, read, state}, nil, nil); err == nil {
			t.Errorf("a write whose change %s makes was taken into the catalogue", name)
		}
	}
	state := Operation{Name: "PUT /api/v2/issues/{key}/state", Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/state", Same: change.Name}
	if _, err := New([]Operation{change, read, state}, nil, nil); err != nil {
		t.Fatalf("a write whose change another write makes: %v", err)
	}
}
