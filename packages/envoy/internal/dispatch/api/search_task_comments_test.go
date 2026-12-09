package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The SQL statement, scanner and display builder all run on the fixture database. The pinned
// main records are independent byte evidence, not expected headlines made by this implementation.
func TestSearchTaskCommentsSurviveBothSourceCuts(t *testing.T) {
	t.Parallel()
	var baseline struct {
		Base string `json:"base"`
		Records []searchTaskOriginRecord `json:"records"`
	}
	searchTaskOriginReadJSON(t, filepath.Join(searchTaskOriginDir, "main.json"), &baseline)
	var expected map[string][]int
	searchTaskOriginReadJSON(t, filepath.Join(searchTaskOriginDir, "task-comments.json"), &expected)
	if baseline.Base != searchTaskOriginBase || len(baseline.Records) == 0 || len(expected) != len(baseline.Records) {
		t.Fatal("baseline identity or source/expectation coverage is incomplete")
	}
	byName := make(map[string]searchTaskOriginRecord, len(baseline.Records))
	for _, record := range baseline.Records {
		if _, duplicate := byName[record.Name]; duplicate {
			t.Fatalf("repeated baseline row %s", record.Name)
		}
		byName[record.Name] = record
	}
	observed := runSearchTaskOriginCases(t, "")
	if len(observed) != len(baseline.Records) {
		t.Fatalf("read %d named sources, baseline holds %d", len(observed), len(baseline.Records))
	}
	compact := func(raw json.RawMessage) []byte {
		t.Helper()
		if len(raw) == 0 {
			return nil
		}
		var into bytes.Buffer
		if err := json.Compact(&into, raw); err != nil {
			t.Fatal(err)
		}
		return into.Bytes()
	}
	for _, got := range observed {
		before, held := byName[got.Name]
		want, named := expected[got.Name]
		if !held || !named {
			t.Fatalf("no baseline/expectation for %s", got.Name)
		}
		if got.InputSHA256 != before.InputSHA256 || got.BeforeSHA256 != before.BeforeSHA256 || got.AfterSHA256 != before.AfterSHA256 {
			t.Fatalf("%s: authored fixture changed after the pinned-main capture", got.Name)
		}
		if got.RawSource != before.RawSource || got.RawWindow != before.RawWindow || got.NormalizedWindow != before.NormalizedWindow || got.WindowStart != before.WindowStart || got.Headline != before.Headline || got.MarkedMarkdown != before.MarkedMarkdown {
			t.Errorf("%s: source, PostgreSQL window/headline or Go cut differs from pinned main", got.Name)
		}
		if (got.Snippet == nil) != (before.Snippet == nil) || got.Snippet != nil && *got.Snippet != *before.Snippet || !bytes.Equal(compact(got.SnippetTree), compact(before.SnippetTree)) {
			t.Errorf("%s: existing API snippet/snippet_tree bytes changed", got.Name)
		}
		if !slices.Equal(got.TaskComments, want) || got.TaskCommentsHeld != (len(want) != 0) {
			t.Errorf("%s: task-comment ordinals %v (member held %t), want %v, omit empty lists", got.Name, got.TaskComments, got.TaskCommentsHeld, want)
		}
		if got.SourceUnknown && !strings.Contains(got.AbsentFields, "/snippet_tree_task_comments") {
			t.Errorf("%s: unknown ask wording did not name the context absent: %s", got.Name, got.AbsentFields)
		}
		if got.Kind == "comment" || got.Kind == "message" {
			if got.TaskCommentsHeld {
				t.Errorf("%s: body-mode hit gained task-comment metadata", got.Name)
			}
		}
	}
}

func TestSearchTaskCommentWireIsOptionalAndAdditive(t *testing.T) {
	t.Parallel()
	field := "snippet_tree_task_comments"
	result := model.SearchResult{Kind: "document", ID: "source",
		Snippet: "&lt;!-- --&gt; <mark>zqorigin</mark>",
		SnippetTree: model.DisplayTree(json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"html","attrs":{"value":"<!-- -->"}}]}]}`)),
		SnippetTreeTaskComments: []int{0}}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	// This reader predates the optional field and deliberately has no place to keep it.
	var older struct {
		Kind string `json:"kind"`
		ID string `json:"id"`
		Snippet string `json:"snippet"`
		Tree json.RawMessage `json:"snippet_tree"`
	}
	if err := json.Unmarshal(raw, &older); err != nil || older.ID != result.ID || older.Snippet != result.Snippet || len(older.Tree) == 0 {
		t.Fatalf("older reader lost existing search fields: %+v, %v", older, err)
	}
	for _, empty := range [][]int{nil, {}} {
		result.SnippetTreeTaskComments = empty
		raw, err = json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		if _, held := fields[field]; held {
			t.Fatal("an empty eligible list must be omitted")
		}
	}
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		_, document := readOpenAPI(t, version)
		var schema struct {
			Properties map[string]struct {
				Type string `json:"type"`
				Items struct { Type string `json:"type"` } `json:"items"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(document.Components.Schemas["SearchResult"], &schema); err != nil {
			t.Fatal(err)
		}
		property, held := schema.Properties[field]
		if !held || property.Type != "array" || property.Items.Type != "integer" || slices.Contains(schema.Required, field) {
			t.Fatalf("SearchResult's origin field is not an optional integer array: %+v, required %v", property, schema.Required)
		}
	})
}

func TestSearchTaskCommentOriginFailureIsASearchError(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	source := string(searchTaskOriginRead(t, "short-unchecked-heading.md"))
	headline := strings.Replace(source, "zqorigin", markStart+"zqorigin"+markEnd, 1)
	broken := strings.Replace(searchRowShape, "1::int, $2::text, null::text[]",
		"1::int, 'changed ' || $2::text, null::text[]", 1)
	if broken == searchRowShape {
		t.Fatal("the scanner fixture has no origin column to corrupt")
	}
	rows, err := database.Pool.Query(t.Context(), broken, headline, source)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	answer, err := scanSearchRows(rows, "zqorigin", searchDefaultLimit, 0, true)
	if err == nil || !strings.Contains(err.Error(), "origin") || len(answer.Results) != 0 {
		t.Fatalf("broken provenance returned a successful page or the wrong error: %+v, %v", answer, err)
	}
}
