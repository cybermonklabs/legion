package api

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// The SQL statement, scanner and display builder all run on the fixture database. The pinned
// main records are independent byte evidence, not expected headlines made by this implementation.
func TestSearchTaskCommentsSurviveBothSourceCuts(t *testing.T) {
	t.Parallel()
	var baseline struct {
		Base    string                   `json:"base"`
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
	// The capture wrote a tree the response left out (unknown ask wording) as null, and the
	// harness requires the observed member absent; both read as no tree.
	compact := func(raw json.RawMessage) []byte {
		t.Helper()
		if len(raw) == 0 || string(raw) == "null" {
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
		wantTree := compact(before.SnippetTree)
		// Keep the pinned capture's tree bytes, adding only the expected edge marks.
		cutStart := before.WindowStart > 1
		cutEnd := before.WindowStart+len([]rune(before.RawWindow)) <= len([]rune(before.RawSource))
		switch got.Name {
		case "go-partial-marker", "go-false-task-div", "task-outside-go-cut",
			"ask-go-partial-marker", "ask-go-false-task-div":
			cutStart, cutEnd = true, true
		}
		var attrs string
		switch {
		case cutStart && cutEnd:
			attrs = `"cutEnd":true,"cutStart":true`
		case cutStart:
			attrs = `"cutStart":true`
		case cutEnd:
			attrs = `"cutEnd":true`
		}
		if attrs != "" {
			wantTree = bytes.Replace(wantTree, []byte(`{"type":"doc",`), []byte(`{"type":"doc","attrs":{`+attrs+`},`), 1)
		}
		if (got.Snippet == nil) != (before.Snippet == nil) || got.Snippet != nil && *got.Snippet != *before.Snippet || !bytes.Equal(compact(got.SnippetTree), wantTree) {
			t.Errorf("%s: snippet/snippet_tree differs from pinned main with expected cut edges:\n%s\n%s", got.Name, got.SnippetTree, wantTree)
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
	result := displaymodel.SearchResult{Kind: "document", ID: "source",
		Snippet:                 "&lt;!-- --&gt; <mark>zqorigin</mark>",
		SnippetTree:             displaymodel.DisplayTree(json.RawMessage(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"html","attrs":{"value":"<!-- -->"}}]}]}`)),
		SnippetTreeTaskComments: []int{0}}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	// This reader predates the optional field and deliberately has no place to keep it.
	var older struct {
		Kind    string          `json:"kind"`
		ID      string          `json:"id"`
		Snippet string          `json:"snippet"`
		Tree    json.RawMessage `json:"snippet_tree"`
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
				Type  string `json:"type"`
				Items struct {
					Type string `json:"type"`
				} `json:"items"`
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

func TestSearchTaskCommentOriginFailureDrawsAsMainAndWarns(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	database := storetest.Open(t)
	// The window and the headline PostgreSQL wrote for this source on pinned main. ts_headline
	// writes the comment as a space, so the scanner sets the headline back into the window and
	// traces the comment to the origin columns. A headline holding the comment's own bytes is
	// read alone, with no provenance, and never reaches the origin this test corrupts.
	record := searchTaskOriginBaselineRecord(t, "short-unchecked-heading")
	if record.StartSel != markStart || record.StopSel != markEnd || !record.PairFree || record.WindowStart != 1 ||
		record.RawSource != record.NormalizedWindow {
		t.Fatalf("the baseline row is not read with searchRowShape's sentinels, window start and source: %+v", record)
	}
	scan := func(shape string) (displaymodel.SearchResponse, error) {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), shape, record.Headline, record.NormalizedWindow)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		return scanSearchRows(rows, "zqorigin", searchDefaultLimit, 0, true)
	}
	intact, err := scan(searchRowShape)
	if err != nil || len(intact.Results) != 1 || !slices.Equal(intact.Results[0].SnippetTreeTaskComments, []int{0}) {
		t.Fatalf("the intact origin was not traced to its task: %+v, %v", intact, err)
	}
	broken := strings.Replace(searchRowShape, "1::int, $2::text, null::text[]",
		"1::int, 'changed ' || $2::text, null::text[]", 1)
	if broken == searchRowShape {
		t.Fatal("the scanner fixture has no origin column to corrupt")
	}
	// Keep an intact hit beside the broken one so a miss cannot clear the whole page's ordinals.
	broken = strings.Replace(broken, "'0f3b7c1e-8f0a-4a2b-9c6d-2b1f5a7e4c10'::text", "'broken-origin'::text", 1)
	logged := captureLog(t)
	answer, err := scan(broken + " union all " + searchRowShape)
	if err != nil || len(answer.Results) != 2 {
		t.Fatalf("broken provenance failed the page: %+v, %v", answer, err)
	}
	var brokenHits, intactHits int
	for _, hit := range answer.Results {
		if hit.ID != "broken-origin" {
			intactHits++
			if !slices.Equal(hit.SnippetTreeTaskComments, []int{0}) {
				t.Errorf("the intact hit lost its ordinals: %+v", hit)
			}
			continue
		}
		brokenHits++
		mode := texttrees.ModeOfKind(hit.Kind)
		snippet := pmdoc.SearchSnippet(record.Headline, record.NormalizedWindow, record.StartSel, record.StopSel, mode)
		want := pmdoc.DisplaySnippetJSON(snippet.Markdown, record.StartSel, record.StopSel, mode)
		if len(want) == 0 || !bytes.Equal(hit.SnippetTree, want) || len(hit.SnippetTreeTaskComments) != 0 {
			t.Errorf("broken hit draws %s with ordinals %v, want main's tree %s with no ordinals",
				hit.SnippetTree, hit.SnippetTreeTaskComments, want)
		}
		if hit.Snippet != intact.Results[0].Snippet {
			t.Errorf("the broken hit's snippet = %q, want %q", hit.Snippet, intact.Results[0].Snippet)
		}
	}
	if brokenHits != 1 || intactHits != 1 {
		t.Fatalf("read %d broken hits and %d intact hits, want one each", brokenHits, intactHits)
	}
	var warnings []string
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, searchSnippetOriginMissEvent) {
			warnings = append(warnings, line)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "level=WARN") ||
		!strings.Contains(warnings[0], "kind=document ") || !strings.Contains(warnings[0], "id=broken-origin ") ||
		!strings.Contains(warnings[0], "error=") {
		t.Fatalf("logged %q, want one warning naming the broken hit, kind and error", warnings)
	}
}

// searchTaskOriginBaselineRecord is the pinned-main record of the named source (main.json).
func searchTaskOriginBaselineRecord(t *testing.T, name string) searchTaskOriginRecord {
	t.Helper()
	var baseline struct {
		Records []searchTaskOriginRecord `json:"records"`
	}
	searchTaskOriginReadJSON(t, filepath.Join(searchTaskOriginDir, "main.json"), &baseline)
	for _, record := range baseline.Records {
		if record.Name == name {
			return record
		}
	}
	t.Fatalf("main.json holds no record %s", name)
	return searchTaskOriginRecord{}
}
