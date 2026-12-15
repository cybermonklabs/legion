package pmdoc

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const searchOriginBaselines = "../api/testdata/search_task_origins"

type searchOriginBaseline struct {
	Name             string          `json:"name"`
	Kind             string          `json:"kind"`
	RawSource        string          `json:"raw_source"`
	WindowStart      int             `json:"window_start"`
	NormalizedWindow string          `json:"normalized_window"`
	Headline         string          `json:"ts_headline"`
	Start            string          `json:"start_sel"`
	Stop             string          `json:"stop_sel"`
	PairFree         bool            `json:"pair_free"`
	Marked           string          `json:"marked_markdown"`
	Tree             json.RawMessage `json:"statement_snippet_tree"`
	Unknown          bool            `json:"source_unknown"`
	Ask              json.RawMessage `json:"authored_ask"`
}

func readSearchOriginJSON(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(searchOriginBaselines, name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func baselineAskPieces(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var ask struct {
		Question string `json:"question"`
		Options  []struct {
			Label       *string `json:"label"`
			Description *string `json:"description"`
		} `json:"options"`
		Answer *struct {
			Text     *string  `json:"text"`
			Selected []string `json:"selected"`
		} `json:"answer"`
	}
	if err := json.Unmarshal(raw, &ask); err != nil {
		t.Fatal(err)
	}
	pieces := []string{ask.Question, " "}
	for index, option := range ask.Options {
		if index != 0 {
			pieces = append(pieces, " ")
		}
		if option.Label != nil {
			pieces = append(pieces, *option.Label)
		}
		if option.Label != nil && option.Description != nil {
			pieces = append(pieces, " ")
		}
		if option.Description != nil {
			pieces = append(pieces, *option.Description)
		}
	}
	pieces = append(pieces, " ")
	if ask.Answer != nil && ask.Answer.Text != nil {
		pieces = append(pieces, *ask.Answer.Text)
	}
	pieces = append(pieces, " ")
	if ask.Answer != nil {
		for index, label := range ask.Answer.Selected {
			if index != 0 {
				pieces = append(pieces, " ")
			}
			pieces = append(pieces, label)
		}
	}
	return pieces
}

// Every named PostgreSQL capture goes through both display builders. Equality is byte-for-byte,
// including highlights and HTML values, not a comparison of flattened text or parsed structure.
func TestSearchTaskCommentOrigins(t *testing.T) {
	t.Parallel()
	var baseline struct {
		Base    string                 `json:"base"`
		Records []searchOriginBaseline `json:"records"`
	}
	readSearchOriginJSON(t, "main.json", &baseline)
	var expected map[string][]int
	readSearchOriginJSON(t, "task-comments.json", &expected)
	if baseline.Base != "f6e969538d9747d457ad3cf40e39593b7e7e07c6" || len(baseline.Records) == 0 || len(baseline.Records) != len(expected) {
		t.Fatal("incomplete pinned-main origin baselines")
	}
	for _, record := range baseline.Records {
		t.Run(record.Name, func(t *testing.T) {
			want, named := expected[record.Name]
			if !named {
				t.Fatal("no ordinal expectation")
			}
			mode := DisplayLatest
			if record.Kind == "comment" || record.Kind == "message" {
				mode = DisplayBody
			}
			window := record.NormalizedWindow
			if !record.PairFree {
				window = ""
			}
			cut := SearchSnippet(record.Headline, window, record.Start, record.Stop, mode, DisplayRenderingGrammar(false))
			if cut.Markdown != record.Marked {
				t.Fatal("placed snippet changed pinned main's marked Markdown")
			}
			source := SearchSource{Text: record.RawSource, WindowStart: record.WindowStart}
			if record.Kind == "ask" {
				source.Pieces = baselineAskPieces(t, record.Ask)
			}
			if record.Unknown {
				source = SearchSource{}
			}
			got, eligible, err := DisplaySearchSnippetJSON(cut, window, record.Start, record.Stop, mode, DisplayRenderingGrammar(false), source)
			if err != nil {
				t.Fatal(err)
			}
			ordinary := DisplaySnippetJSON(cut.Markdown, record.Start, record.Stop, mode, DisplayRenderingGrammar(false))
			if !bytes.Equal(got, ordinary) {
				t.Fatalf("context-aware tree changed ordinary DisplaySnippetJSON bytes:\n%s\n%s", got, ordinary)
			}
			// Negative eligibility cases still need an exact HTML node to decide. Otherwise
			// a cut that lost the comment would make a false-task/trailing-text row vacuous.
			count := 1
			switch record.Name {
			case "sql-start-inside-comment", "ask-sql-start-inside-comment",
				"other-comment-value", "task-outside-go-cut", "body-comment", "body-message":
				count = 0
			case "ordinary-then-task-html-atoms", "ask-selected-label":
				count = 2
			}
			if actual := exactSearchCommentNodes(t, got); actual != count {
				t.Fatalf("fixture has %d exact comment HTML nodes, want %d", actual, count)
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, record.Tree); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, compact.Bytes()) {
				t.Fatalf("snippet tree differs from pinned main:\n%s\n%s", got, compact.Bytes())
			}
			if !slices.Equal(eligible, want) {
				t.Errorf("eligible ordinals %v, want %v", eligible, want)
			}
		})
	}
}

func TestSearchTaskCommentOriginsRejectsBrokenProvenance(t *testing.T) {
	t.Parallel()
	input, err := os.ReadFile(filepath.Join(searchOriginBaselines, "short-unchecked-heading.md"))
	if err != nil {
		t.Fatal(err)
	}
	raw := string(input)
	marked := strings.Replace(raw, "zqorigin", snippetStart+"zqorigin"+snippetStop, 1)
	// The headline PostgreSQL writes for this source (main.json): the matched words alone, which
	// the cut sets back into the whole source with its provenance. A headline holding the
	// comment's bytes would be read alone, with none, and so test only the untraceable case below.
	headline := snippetStart + "zqorigin" + snippetStop + " follows this task"
	cut := SearchSnippet(headline, raw, snippetStart, snippetStop, DisplayLatest, DisplayRenderingGrammar(false))
	if cut.Markdown != marked || len(cut.sourcePieces()) == 0 {
		t.Fatalf("the cut is not the whole source placed with its provenance: %q", cut.Markdown)
	}
	requireSearchCutPieces(t, cut, raw)
	valid := SearchSource{Text: raw, WindowStart: 1}
	got, eligible, err := DisplaySearchSnippetJSON(cut, raw, snippetStart, snippetStop, DisplayLatest, DisplayRenderingGrammar(false), valid)
	if err != nil || !slices.Equal(eligible, []int{0}) {
		t.Fatalf("the placed comment was not traced to its task: eligible %v, error %v", eligible, err)
	}
	if count := exactSearchCommentNodes(t, got); count != 1 {
		t.Fatalf("the placed cut holds %d exact comment HTML nodes, want one", count)
	}
	for _, source := range []SearchSource{
		{Text: raw, WindowStart: 0},
		{Text: raw, WindowStart: 1000},
		{Text: "changed " + raw, WindowStart: 1},
		{Text: raw, WindowStart: 1, Pieces: []string{"different pieces"}},
	} {
		if _, _, err := DisplaySearchSnippetJSON(cut, raw, snippetStart, snippetStop, DisplayLatest, DisplayRenderingGrammar(false), source); err == nil {
			t.Errorf("broken origin source %+v succeeded", source)
		}
	}
	// A headline read alone, or a comment spanning a gap in provenance, is not guessed eligible.
	for _, untraceable := range []SearchCut{
		{Markdown: cut.Markdown},
		{Markdown: cut.Markdown, pieces: []sourcePiece{{0, 10, 0}, {11, len(cut.Markdown), 11}}},
	} {
		got, eligible, err := DisplaySearchSnippetJSON(untraceable, raw, snippetStart, snippetStop, DisplayLatest, DisplayRenderingGrammar(false), SearchSource{Text: raw, WindowStart: 1})
		if err != nil || len(eligible) != 0 || !bytes.Equal(got, DisplaySnippetJSON(untraceable.Markdown, snippetStart, snippetStop, DisplayLatest, DisplayRenderingGrammar(false))) {
			t.Fatalf("untraceable occurrence: eligible %v, error %v", eligible, err)
		}
	}
}

// A bounded window that ends in a space search_text inserted, where the source holds a space of its
// own next, aligns within the bounded text: matched against the whole text, the inserted space
// would be taken for the source's, and the window would read as losing source bytes. A window of
// the whole text over the same source, with or without an inserted space before the source's own,
// still aligns against the whole text, each byte of the source's tail at its own place.
func TestASearchWindowEndingInAnInsertedSpaceAlignsWithinItsBound(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", SearchWindowChars)
	source := SearchSource{Text: head + " tail", WindowStart: 1}
	for _, row := range []struct {
		window string
		tail   int
	}{
		{head + " ", -1},
		{head + " tail", len(head) + 1},
		{head + "  tail", len(head) + 2},
	} {
		origins, err := newSearchOrigins(row.window, source, DisplayRenderingGrammar(false))
		if err != nil {
			t.Fatalf("the window %q does not align: %v", row.window[len(head):], err)
		}
		if at, ok := contiguousSource(origins.alignment, 0, len(head)); !ok || at != 0 {
			t.Errorf("the window %q places the bounded text at %d (%t), want 0", row.window[len(head):], at, ok)
		}
		if row.tail < 0 {
			continue
		}
		if at, ok := contiguousSource(origins.alignment, row.tail, row.tail+len("tail")); !ok || at != len(head)+1 {
			t.Errorf("the window %q places the tail at %d (%t), want %d", row.window[len(head):], at, ok, len(head)+1)
		}
	}
}

func requireSearchCutPieces(t *testing.T, cut SearchCut, source string) {
	t.Helper()
	last := 0
	for _, piece := range cut.sourcePieces() {
		width := piece.to - piece.from
		if piece.from < last || width <= 0 || piece.to > len(cut.Markdown) || piece.at < 0 || piece.at+width > len(source) ||
			cut.Markdown[piece.from:piece.to] != source[piece.at:piece.at+width] {
			t.Fatalf("snippet piece %+v does not reconstruct its source bytes", piece)
		}
		last = piece.to
	}
}

func exactSearchCommentNodes(t *testing.T, raw json.RawMessage) int {
	t.Helper()
	type node struct {
		Type  string `json:"type"`
		Attrs struct {
			Value string `json:"value"`
		} `json:"attrs"`
		Content []*node `json:"content"`
	}
	var root node
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	count := 0
	var visit func(*node)
	visit = func(current *node) {
		if current.Type == "html" && current.Attrs.Value == TaskFormComment {
			count++
		}
		for _, child := range current.Content {
			visit(child)
		}
	}
	visit(&root)
	return count
}
