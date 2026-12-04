package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// stubTextSpec is one entry of packages/dispatch/e2e/stub/answers/texts.json: the name a stub
// builder reads the tree under, the markdown itself or the pmdoc testdata corpus file holding it,
// and the display reading that api/text_trees.go gives that field.
type stubTextSpec struct {
	Name        string   `json:"name"`
	Markdown    *string  `json:"markdown,omitempty"`
	Corpus      string   `json:"corpus,omitempty"`
	Reading     string   `json:"reading"`
	SnippetMode string   `json:"snippet_mode,omitempty"`
	Tokens      []string `json:"tokens,omitempty"`
}

// stubTreeEntry is one entry of packages/dispatch/e2e/stub/answers/trees.json: the text and the
// display tree Go's own reader produced for it.
type stubTreeEntry struct {
	Reading  string          `json:"reading"`
	Markdown string          `json:"markdown"`
	Tokens   []string        `json:"tokens,omitempty"`
	Tree     json.RawMessage `json:"tree"`
}

func stubAnswersDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(pmdocSourceDir(t), "..", "..", "..", "..", "dispatch", "e2e", "stub", "answers")
}

func stubTextsPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(stubAnswersDir(t), "texts.json")
}

func stubTreesPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(stubAnswersDir(t), "trees.json")
}

// TestStubDisplayTrees reads packages/dispatch/e2e/stub/answers/texts.json and writes, or under
// --check verifies, packages/dispatch/e2e/stub/answers/trees.json. Every tree is this package's
// own reading (ReadForDisplay or DisplaySnippetJSON), so stub builders carry the exact display
// trees the server sends and never the browser editor's parse.
//
//	go test ./internal/dispatch/pmdoc/ -run TestStubDisplayTrees
//	go test ./internal/dispatch/pmdoc/ -run TestStubDisplayTrees -args --check
func TestStubDisplayTrees(t *testing.T) {
	t.Parallel()
	textsPath := stubTextsPath(t)
	treesPath := stubTreesPath(t)

	raw, err := os.ReadFile(textsPath)
	if err != nil {
		t.Fatalf("read %s: %v", textsPath, err)
	}
	var specs []stubTextSpec
	if err := json.Unmarshal(raw, &specs); err != nil {
		t.Fatalf("decode %s: %v", textsPath, err)
	}

	testdataRoot := filepath.Join(pmdocSourceDir(t), "testdata")
	trees := make(map[string]stubTreeEntry, len(specs))
	for index, spec := range specs {
		if spec.Name == "" {
			t.Fatalf("texts.json[%d]: name must be non-empty", index)
		}
		if _, dup := trees[spec.Name]; dup {
			t.Fatalf("texts.json[%d]: duplicate name %q", index, spec.Name)
		}
		markdown := readStubTextMarkdown(t, testdataRoot, spec)
		if markdown == "" {
			t.Fatalf("texts.json[%q]: empty text has no display tree; omit it from texts.json", spec.Name)
		}
		for _, token := range spec.Tokens {
			if token == "" {
				t.Fatalf("texts.json[%q]: empty placeholder token", spec.Name)
			}
			placeholder := "{{" + token + "}}"
			if !strings.Contains(markdown, placeholder) {
				t.Fatalf("texts.json[%q]: declared token %q (%s) does not appear in markdown", spec.Name, token, placeholder)
			}
		}
		tree := readStubDisplayTree(t, spec, markdown)
		if !stubTreeHasContent(t, spec.Name, tree) {
			t.Fatalf("texts.json[%q]: reading %s produced an empty display tree", spec.Name, spec.Reading)
		}
		trees[spec.Name] = stubTreeEntry{
			Reading:  spec.Reading,
			Markdown: markdown,
			Tokens:   spec.Tokens,
			Tree:     tree,
		}
	}

	encoded := encodeStubTrees(t, trees)
	if *checkWebFixture {
		committed, err := os.ReadFile(treesPath)
		if err != nil {
			t.Fatalf("read %s: %v (run `go test ./internal/dispatch/pmdoc/ -run TestStubDisplayTrees`)", treesPath, err)
		}
		if !bytes.Equal(committed, encoded) {
			t.Fatalf("the committed stub display trees are stale: run `go test ./internal/dispatch/pmdoc/ -run TestStubDisplayTrees`")
		}
		t.Logf("stub display trees up to date (%d texts)", len(trees))
		return
	}
	if err := os.MkdirAll(filepath.Dir(treesPath), 0o755); err != nil {
		t.Fatalf("make %s's folder: %v", treesPath, err)
	}
	if err := os.WriteFile(treesPath, encoded, 0o644); err != nil {
		t.Fatalf("write %s: %v", treesPath, err)
	}
	t.Logf("wrote %d stub display trees to %s", len(trees), treesPath)
}

func readStubTextMarkdown(t *testing.T, testdataRoot string, spec stubTextSpec) string {
	t.Helper()
	hasMarkdown := spec.Markdown != nil
	hasCorpus := spec.Corpus != ""
	if hasMarkdown == hasCorpus {
		t.Fatalf("texts.json[%q]: set exactly one of markdown or corpus", spec.Name)
	}
	if hasMarkdown {
		return *spec.Markdown
	}
	cleaned := filepath.Clean(spec.Corpus)
	if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, "..") {
		t.Fatalf("texts.json[%q]: corpus path %q escapes testdata", spec.Name, spec.Corpus)
	}
	full := filepath.Join(testdataRoot, cleaned)
	raw, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("texts.json[%q]: read corpus %s: %v", spec.Name, full, err)
	}
	return string(raw)
}

func readStubDisplayTree(t *testing.T, spec stubTextSpec, markdown string) json.RawMessage {
	t.Helper()
	if spec.Reading != "DisplaySnippetJSON" && spec.SnippetMode != "" {
		t.Fatalf("texts.json[%q]: snippet_mode %q is only valid for DisplaySnippetJSON", spec.Name, spec.SnippetMode)
	}
	switch spec.Reading {
	case "DisplayLatest":
		return webDisplayJSON(t, markdown, DisplayLatest)
	case "DisplayVersion":
		return webDisplayJSON(t, markdown, DisplayVersion)
	case "DisplayBody":
		return webDisplayJSON(t, markdown, DisplayBody)
	case "DisplaySnippetJSON":
		mode := DisplayLatest
		switch spec.SnippetMode {
		case "", "DisplayLatest":
			mode = DisplayLatest
		case "DisplayBody":
			mode = DisplayBody
		default:
			t.Fatalf("texts.json[%q]: unknown snippet_mode %q (want DisplayLatest or DisplayBody)", spec.Name, spec.SnippetMode)
		}
		return webSnippetJSON(t, markdown, mode)
	default:
		t.Fatalf("texts.json[%q]: unknown reading %q (want DisplayLatest, DisplayVersion, DisplayBody or DisplaySnippetJSON)", spec.Name, spec.Reading)
		return nil
	}
}

func stubTreeHasContent(t *testing.T, name string, raw json.RawMessage) bool {
	t.Helper()
	var doc struct {
		Type    string            `json:"type"`
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("texts.json[%q]: decode generated tree: %v", name, err)
	}
	return doc.Type == "doc" && len(doc.Content) > 0
}

func encodeStubTrees(t *testing.T, trees map[string]stubTreeEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(trees); err != nil {
		t.Fatalf("encode stub display trees: %v", fmt.Errorf("%w", err))
	}
	// Keep short `"tokens": [...]` arrays on one line (matching Biome's 100-column JSON formatter).
	lines := strings.Split(buf.String(), "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		if lines[i] == `    "tokens": [` {
			var items []string
			j := i + 1
			for j < len(lines) && lines[j] != "    ]," {
				items = append(items, strings.TrimSuffix(strings.TrimSpace(lines[j]), ","))
				j++
			}
			if j < len(lines) && lines[j] == "    ]," {
				inline := `    "tokens": [` + strings.Join(items, ", ") + `],`
				if len(inline) <= 100 {
					out = append(out, inline)
					i = j
					continue
				}
			}
		}
		out = append(out, lines[i])
	}
	return []byte(strings.Join(out, "\n"))
}
