package pmdoc

// gen/compare-writers.ts reads every Markdown it compares with Go's reader at two checkouts. It
// runs this test in each checkout's pmdoc, so that each reading is that checkout's own reader's, and
// copies this file into a checkout that does not have it, removing it again after the run: the file
// therefore uses only what every checkout it compares has, Parse, Node.Equal, fixtures_test.go's
// FromJSON, differential_test.go's diffJSON and the reader's goldmark parse that refusesBlockHTML
// reads with. The test skips unless the script names its input and output files.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"testing"

	"github.com/yuin/goldmark/ast"
)

// readMarkdown is Go's reading of one Markdown: the SHA-256, in hex, of Parse's tree as JSON with
// every block id left out (diffJSON), which is all Node.Equal leaves out, or Parse's refusal; and
// the numbers, from 1, of the lines on which the reader's goldmark parse opens a block of HTML
// (htmlBlockLines). Where the script gives a ProseMirror tree for the Markdown, equal is whether
// Parse's tree is Node.Equal to FromJSON's decoding of it, set wherever both succeed, and
// wantRefusal is FromJSON's refusal of that tree.
type readMarkdown struct {
	Reading     string `json:"reading,omitempty"`
	Refusal     string `json:"refusal,omitempty"`
	HTMLLines   []int  `json:"htmlLines"`
	Equal       *bool  `json:"equal,omitempty"`
	WantRefusal string `json:"wantRefusal,omitempty"`
}

// TestReadMarkdown reads PMDOC_READ_MARKDOWN_IN, one JSON array of Markdown strings, and writes
// PMDOC_READ_MARKDOWN_OUT, one JSON array of their readings (readMarkdown) in the same order.
// PMDOC_READ_MARKDOWN_WANT, where set, names one JSON array as long as the input's, each entry the
// ProseMirror tree (a fixture's pm_json) to compare that Markdown's reading with, or null for none.
func TestReadMarkdown(t *testing.T) {
	t.Parallel()
	in, out := os.Getenv("PMDOC_READ_MARKDOWN_IN"), os.Getenv("PMDOC_READ_MARKDOWN_OUT")
	if in == "" || out == "" {
		t.Skip("PMDOC_READ_MARKDOWN_IN or PMDOC_READ_MARKDOWN_OUT unset; gen/compare-writers.ts runs this")
	}
	raw, err := os.ReadFile(in)
	if err != nil {
		t.Fatal(err)
	}
	var inputs []string
	if err := json.Unmarshal(raw, &inputs); err != nil {
		t.Fatalf("PMDOC_READ_MARKDOWN_IN %s: %v", in, err)
	}
	var wants []*json.RawMessage
	if path := os.Getenv("PMDOC_READ_MARKDOWN_WANT"); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &wants); err != nil {
			t.Fatalf("PMDOC_READ_MARKDOWN_WANT %s: %v", path, err)
		}
		if len(wants) != len(inputs) {
			t.Fatalf("PMDOC_READ_MARKDOWN_WANT %s holds %d trees for %d inputs", path, len(wants), len(inputs))
		}
	}
	read := make([]readMarkdown, len(inputs))
	for index, markdown := range inputs {
		var want *Node
		if wants != nil && wants[index] != nil {
			if want, err = FromJSON(*wants[index]); err != nil {
				read[index].WantRefusal = err.Error()
			}
		}
		read[index].HTMLLines = htmlBlockLines([]byte(markdown))
		doc, err := Parse(markdown)
		if err != nil {
			read[index].Refusal = err.Error()
			continue
		}
		canonical, err := diffJSON(doc)
		if err != nil {
			read[index].Refusal = "the reading does not encode: " + err.Error()
			continue
		}
		sum := sha256.Sum256(canonical)
		read[index].Reading = hex.EncodeToString(sum[:])
		if want != nil {
			equal := doc.Equal(want)
			read[index].Equal = &equal
		}
	}
	encoded, err := json.Marshal(read)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

// htmlBlockLines is the number, from 1, of each line on which a block of HTML that the reader's
// goldmark parse opens starts in source, in document order; none where that parse refuses source.
func htmlBlockLines(source []byte) []int {
	lines := []int{}
	root, err := blockReader.parse(source, false, readBackBudget(), fromStart)
	if err != nil {
		return lines
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if block, ok := node.(*ast.HTMLBlock); ok && entering && block.Lines().Len() > 0 {
			lines = append(lines, 1+bytes.Count(source[:block.Lines().At(0).Start], []byte("\n")))
		}
		return ast.WalkContinue, nil
	})
	return lines
}
