package goingapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const bareHidden = "HIDDEN"

func bareCatalogue(t *testing.T) (Catalogue, Operation) {
	t.Helper()
	comment := Operation{
		Name: "POST /api/v2/issues/{key}/comments", Method: http.MethodPost, Pattern: "/api/v2/issues/{key}/comments",
		Description: "Add a comment to an issue.",
		Records:     map[string]string{"reply_to": "GET /api/v2/issues/{key}/comments"},
		People:      []string{"owner"},
		Query:       []Parameter{{Name: "limit", Schema: json.RawMessage(`{"type":"integer"}`)}, {Name: "q", Schema: json.RawMessage(`{"type":"string"}`)}},
		Body:        json.RawMessage(`{"$ref":"#/components/schemas/CommentInput"}`),
	}
	comments := Operation{Name: "GET /api/v2/issues/{key}/comments", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}/comments"}
	catalogue, err := New([]Operation{comment, comments}, nil, map[string]json.RawMessage{
		"CommentInput": json.RawMessage(`{"type":"object","properties":{
			"body":{"type":"string"},
			"kind":{"type":"string","enum":["note","question"]},
			"due":{"anyOf":[{"type":"string","format":"date"},{"type":"null"}]},
			"assignee":{"anyOf":[{"type":"string","format":"email"},{"type":"null"}]},
			"blocked_by":{"type":"array","items":{"type":"string"}},
			"reply_to":{"type":"string"},
			"owner":{"type":"string"},
			"count":{"type":"integer"},
			"parent":{"type":"string"},
			"anchor":{"$ref":"#/components/schemas/Anchor"}}}`),
		"Anchor": json.RawMessage(`{"type":"object","properties":{"body":{"type":"string"},"side":{"const":"left"}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return catalogue, comment
}

func TestACallKeepsOnlyTheStringsItsRoutesSchemaFixesWhereverTheyStand(t *testing.T) {
	t.Parallel()
	catalogue, comment := bareCatalogue(t)
	call := Call{Method: http.MethodPost, Path: "/api/v2/issues/FERRY-1/comments",
		Query: map[string]QueryValues{"limit": {"20"}, "q": {"SECRET query"}},
		Body: map[string]any{
			"body": "SECRET body", "kind": "note", "due": "2026-12-31", "assignee": "ana@example.com",
			"blocked_by": []any{"SECRET-1"}, "reply_to": "c-1", "owner": "bob@example.com", "count": json.Number("3"),
			"parent": "$0", "anchor": map[string]any{"body": map[string]any{"body": "SECRET deep"}, "side": "left"},
			"undeclared": "SECRET undeclared",
		}}
	bare := catalogue.Bare(call, bareHidden)
	raw, err := bare.Raw()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET") {
		t.Errorf("the bare call still holds words: %s", raw)
	}
	for _, kept := range []string{`"POST"`, `"/api/v2/issues/FERRY-1/comments"`, `"limit":"20"`, `"kind":"note"`, `"due":"2026-12-31"`,
		`"assignee":"ana@example.com"`, `"reply_to":"c-1"`, `"owner":"bob@example.com"`, `"count":3`, `"parent":"$0"`, `"side":"left"`} {
		if !strings.Contains(string(raw), kept) {
			t.Errorf("the bare call lost %s: %s", kept, raw)
		}
	}
	if hidden := strings.Count(string(raw), bareHidden); hidden != 5 {
		t.Errorf("the bare call hides %d strings, want 5 (the query text, the body, the list, the deep body, the undeclared member): %s", hidden, raw)
	}
	values := catalogue.Values(comment, call, map[string]string{"key": "FERRY-1"}, []int{0})
	for _, value := range values {
		value.Shown = "the spec of SECRET-7"
		shown := catalogue.BareValue(comment, value, bareHidden)
		secret := strings.Contains(string(value.Value), "SECRET")
		switch {
		case shown.Shown != bareHidden:
			t.Errorf("the value %s %s still calls its record %q", value.In, value.Name, shown.Shown)
		case strings.Contains(string(shown.Value), "SECRET"):
			t.Errorf("the value %s %s still shows %s", value.In, value.Name, shown.Value)
		case !secret && string(shown.Value) != string(value.Value):
			t.Errorf("the value %s %s became %s, want %s kept", value.In, value.Name, shown.Value, value.Value)
		case shown.Name != value.Name || shown.In != value.In || shown.Type != value.Type || shown.Editable != value.Editable:
			t.Errorf("the value %+v changed its shape to %+v", value, shown)
		}
	}
	if called := catalogue.BareValue(comment, Value{In: "path", Name: "key"}, bareHidden).Shown; called != "" {
		t.Errorf("a value whose record no read calls anything became %q, want nothing", called)
	}
	if after := catalogue.BareObject(comment, json.RawMessage(`{"body":{"body":"SECRET"},"kind":"note","version":4}`), bareHidden); strings.Contains(string(after), "SECRET") ||
		!strings.Contains(string(after), `"kind":"note"`) || !strings.Contains(string(after), `"version":4`) {
		t.Errorf("the members after the change show %s, want the kind and the version and no words", after)
	}
}

func TestACallTheCatalogueDoesNotHoldKeepsNoStringOfItsBody(t *testing.T) {
	t.Parallel()
	catalogue, _ := bareCatalogue(t)
	call := Call{Method: http.MethodPost, Path: "/api/v2/nowhere", Query: map[string]QueryValues{"limit": {"20"}},
		Body: map[string]any{"kind": "note", "body": "SECRET"}}
	raw, err := catalogue.Bare(call, bareHidden).Raw()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "note") || strings.Contains(string(raw), `"20"`) ||
		!strings.Contains(string(raw), "/api/v2/nowhere") {
		t.Errorf("an unknown call becomes %s, want its path and no string of its query or body", raw)
	}
}

func TestANewIssueKeepsTheProjectItsRowShowsAndHidesItsTitle(t *testing.T) {
	t.Parallel()
	made := Operation{Name: "POST /api/v2/issues", Method: http.MethodPost, Pattern: "/api/v2/issues", Kept: KeptMade,
		Body: json.RawMessage(`{"type":"object","properties":{"project":{"type":"string"},"title":{"type":"string"}}}`)}
	catalogue, err := New([]Operation{made}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := catalogue.Bare(Call{Method: http.MethodPost, Path: "/api/v2/issues", Body: map[string]any{"project": "FERRY", "title": "SECRET"}}, bareHidden).Raw()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET") || !strings.Contains(string(raw), `"project":"FERRY"`) {
		t.Errorf("the bare new issue reads %s, want its project and no words of its title", raw)
	}
	if kept := catalogue.BareObject(made, json.RawMessage(`{"project":"SECRET words"}`), bareHidden); strings.Contains(string(kept), "SECRET") {
		t.Errorf("a new issue keeps words that are no project's key as its project: %s", kept)
	}
	made.Kept = ""
	if kept := catalogue.BareObject(made, json.RawMessage(`{"project":"FERRY"}`), bareHidden); strings.Contains(string(kept), "FERRY") {
		t.Errorf("a route that makes no kept issue keeps the member named project: %s", kept)
	}
}
