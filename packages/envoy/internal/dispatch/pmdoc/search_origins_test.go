package pmdoc

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
			cut := SearchSnippet(record.Headline, window, record.Start, record.Stop, mode)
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
			got, eligible, err := DisplaySearchSnippetJSON(cut, window, record.Start, record.Stop, mode, source)
			if err != nil {
				t.Fatal(err)
			}
			ordinary := DisplaySnippetJSON(cut.Markdown, record.Start, record.Stop, mode)
			if !bytes.Equal(got, ordinary) {
				t.Fatalf("context-aware tree changed ordinary DisplaySnippetJSON bytes:\n%s\n%s", got, ordinary)
			}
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

func requireSearchCutPieces(t *testing.T, cut SearchCut, source string) {
	t.Helper()
	last := 0
	for _, piece := range cut.SourcePieces() {
		width := piece.To - piece.From
		if piece.From < last || width <= 0 || piece.To > len(cut.Markdown) || piece.At < 0 || piece.At+width > len(source) ||
			cut.Markdown[piece.From:piece.To] != source[piece.At:piece.At+width] {
			t.Fatalf("snippet piece %+v does not reconstruct its source bytes", piece)
		}
		last = piece.To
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
