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

func TestAWriteThatMakesAnothersChangeNamesAWriteOrStandsForItself(t *testing.T) {
	t.Parallel()
	change := Operation{Name: "PATCH /api/v2/issues/{key}", Method: http.MethodPatch, Pattern: "/api/v2/issues/{key}"}
	read := Operation{Name: "GET /api/v2/issues/{key}", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}"}
	state := Operation{Name: "PUT /api/v2/issues/{key}/state", Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/state", Same: read.Name}
	if _, err := New([]Operation{change, read, state}, nil, nil); err == nil {
		t.Error("a write whose change a read makes was taken into the catalogue")
	}
	for name, operations := range map[string][]Operation{"the write it names": {change, read}, "no write of that name": {read}} {
		state.Same = change.Name
		if _, err := New(append(operations, state), nil, nil); err != nil {
			t.Errorf("a write whose change another write makes, in a catalogue that holds %s: %v", name, err)
		}
	}
}

// A write that sends to a session on an issue names by Alone a write of the catalogue that sends
// the same to the session with no issue, and names the session by a Prefix "session:" member.
func TestAWriteThatSendsToASessionAloneNamesAWriteAndItsSessionMember(t *testing.T) {
	t.Parallel()
	agents := Operation{Name: "GET /api/v2/agents", Method: http.MethodGet, Pattern: "/api/v2/agents"}
	alone := Operation{Name: "POST /api/v2/agents/{session_id}/messages", Method: http.MethodPost, Pattern: "/api/v2/agents/{session_id}/messages"}
	read := Operation{Name: "GET /api/v2/agents/{session_id}/messages", Method: http.MethodGet, Pattern: "/api/v2/agents/{session_id}/messages"}
	onIssue := Operation{Name: "POST /api/v2/issues/{key}/messages", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/messages",
		Records: map[string]string{"target": agents.Name}, Prefix: map[string]string{"target": "session:"}}
	for name, tc := range map[string]struct {
		alone  string
		prefix map[string]string
		taken  bool
	}{
		"a write, and a session member":      {alone.Name, onIssue.Prefix, true},
		"a read":                             {read.Name, onIssue.Prefix, false},
		"no operation of the catalogue":      {"POST /api/v2/agents/{session_id}/notes", onIssue.Prefix, false},
		"a write, and no member of sessions": {alone.Name, map[string]string{"target": "role:"}, false},
	} {
		sends := onIssue
		sends.Alone, sends.Prefix = tc.alone, tc.prefix
		if _, err := New([]Operation{agents, alone, read, sends}, nil, nil); (err == nil) != tc.taken {
			t.Errorf("%s: New answered %v; want it taken into the catalogue: %t", name, err, tc.taken)
		}
	}
}

func TestMembersOnlyOneWriteCarriesStandBesideTheWriteThatMakesItsOtherChanges(t *testing.T) {
	t.Parallel()
	change := Operation{Name: "PATCH /api/v2/issues/{key}", Method: http.MethodPatch, Pattern: "/api/v2/issues/{key}"}
	state := Operation{Name: "PUT /api/v2/issues/{key}/state", Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/state",
		Beyond: []string{"include_children"}}
	if _, err := New([]Operation{change, state}, nil, nil); err == nil {
		t.Error("a write that names members only it carries, and no write that makes its other changes, was taken into the catalogue")
	}
	state.Same = change.Name
	if _, err := New([]Operation{change, state}, nil, nil); err != nil {
		t.Errorf("a write that names members only it carries beside the write that makes its other changes: %v", err)
	}
}

func TestALongNameIsCutAfterItsLastWholeWord(t *testing.T) {
	t.Parallel()
	const question = "May the nightly backup job start one hour later, at 03:00, so it runs after the attachments sync?"
	for _, tc := range []struct {
		words string
		most  int
		want  string
	}{
		{question, 60, "May the nightly backup job start one hour later, at 03:00…"},
		{question, 59, "May the nightly backup job start one hour later, at 03:00…"},
		{question, 0, question},
		{"Short  and\nwhole", 60, "Short and whole"},
		{"Ten words", 9, "Ten words"},
		{"Supercalifragilistic expialidocious", 10, "Supercalif…"},
		{"one two three", 7, "one two…"},
	} {
		if got := Cut(tc.words, tc.most); got != tc.want {
			t.Errorf("Cut(%q, %d) = %q, want %q", tc.words, tc.most, got, tc.want)
		}
	}
}
