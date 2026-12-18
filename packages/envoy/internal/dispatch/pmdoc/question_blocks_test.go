package pmdoc

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// askBlockScannerCase is one row of testdata/ask-block-scanner.json, the one corpus of the two
// hand-written block scanners: this package's QuestionBlocks and packages/contracts'
// readAskBlocks (dispatch-block-reader.ts), whose test reads the same file. A row is a document
// (Lines, joined by line feeds), the ids of the ask blocks that open in it (IDs), and the rule it
// holds (Why). Pmdoc says whether Parse holds the row too: the rows it parses without refusing the
// document (a block with a body and a closing fence) are held to the ask blocks it reads, and the
// others, openers with no body that a scanner reads and the parser refuses in a write, to the
// scanners alone.
type askBlockScannerCase struct {
	Name  string   `json:"name"`
	Why   string   `json:"why"`
	Pmdoc bool     `json:"pmdoc"`
	Lines []string `json:"lines"`
	IDs   []string `json:"ids"`
}

// QuestionBlocks reads an ask block only where the parser opens one, and each row of the shared
// corpus holds its ids to Parse too where the row says the parser reads it. A backslash in a
// footnote's label escapes the `]` after it, as the renderer writes a label that holds one
// (escapeFootnoteLabel), so a block or a fence written on that label's line opens there, and the
// definition's later blocks stand four columns in, as the renderer writes them. A label of a form
// feed is a label: goldmark's white space is the space, the tab and the line endings alone. A line
// four columns or more past its containers opens no block: it is indented code. A later line of a
// paragraph there, an inline code span's among them, can open no block either, but a write
// refuses such a line, so no version holds one. After a front-matter opener that no line closes,
// no typed block opens at the document's level (frontmatterAttempt). The corpus holds no `$`, so
// the math grammar reads each row as the base grammar does: QuestionBlocks in either grammar reads
// the row's ids, and so does the math read (ParseRendered) of a row the parser reads. A document
// that starts with a byte order mark is read as the document without it, as Parse reads it: an ask
// block opened on the first line behind the mark opens, and front matter behind it is front matter.
// A second mark is the first line's first character, so the line behind two marks opens no block
// and no front matter.
func TestQuestionBlocksReadTheAskBlocksPmdocReads(t *testing.T) {
	raw, err := os.ReadFile("testdata/ask-block-scanner.json")
	if err != nil {
		t.Fatalf("read the shared corpus: %v", err)
	}
	var corpus []askBlockScannerCase
	if err := json.Unmarshal(raw, &corpus); err != nil || len(corpus) == 0 {
		t.Fatalf("parse the shared corpus: %v (%d rows)", err, len(corpus))
	}
	for _, test := range corpus {
		t.Run(test.Name, func(t *testing.T) {
			markdown := strings.Join(test.Lines, "\n")
			if test.Pmdoc {
				for _, read := range []struct {
					name  string
					parse func(string) (*Node, error)
				}{
					{"Parse", Parse},
					{"the math read", func(markdown string) (*Node, error) { return ParseRendered(markdown, true) }},
				} {
					tree, err := read.parse(markdown)
					if err != nil {
						t.Fatalf("%s refuses the markdown: %v", read.name, err)
					}
					if parsed := askIDsOf(tree); !slices.Equal(parsed, test.IDs) {
						t.Fatalf("%s reads the ask blocks %q, want %q", read.name, parsed, test.IDs)
					}
				}
			}
			for _, math := range []bool{false, true} {
				if scanned := questionBlockIDs(QuestionBlocks(markdown, math)); !slices.Equal(scanned, test.IDs) {
					t.Errorf("QuestionBlocks with math %t reads the ask blocks %q, want %q (%s)", math, scanned, test.IDs, test.Why)
				}
			}
		})
	}
}

// askIDsOf is the id of every ask block of tree, in document order.
func askIDsOf(tree *Node) []string {
	var ids []string
	Walk(tree, func(node *Node) bool {
		if node.Type == "ask" {
			ids = append(ids, node.ID())
		}
		return true
	})
	return ids
}

// questionBlockIDs is the id of each of blocks, in order.
func questionBlockIDs(blocks []QuestionBlock) []string {
	var ids []string
	for _, block := range blocks {
		ids = append(ids, block.ID)
	}
	return ids
}

// questionBlocksMathCase is one row of testdata/question-blocks-math.json, which this package
// writes from questionBlocksMathCases (holdBrowsersFile) and packages/contracts'
// dispatch-block-reader.test.ts reads: a document (Markdown), the grammar it is read in (Math, as
// QuestionBlocks' math and ParseRendered's), and the ids of the ask blocks the parser opens in it
// (IDs). Both block scanners, QuestionBlocks and readAskBlocks, are held to the same ids.
type questionBlocksMathCase struct {
	Name     string   `json:"name"`
	Markdown string   `json:"markdown"`
	Math     bool     `json:"math"`
	IDs      []string `json:"ids"`
}

// questionBlocksMathCases is each document of a dollar fence's rules (mathBlockParser), read in the
// math grammar and in the base grammar, with the ask blocks each grammar's parse opens in it.
func questionBlocksMathCases() []questionBlocksMathCase {
	ask := func(id string) string { return ":::ask{#" + id + "}\nWhich?\n:::\n" }
	documents := []struct {
		name       string
		markdown   string
		math, base []string
	}{
		{
			name:     "a formula holding a `~~~` line before an ask block",
			markdown: "$$\n~~~\n$$\n\n" + ask("after"),
			// In the base grammar the `~~~` interrupts the paragraph `$$` and opens a fence that
			// nothing closes, which holds the ask block.
			math: []string{"after"}, base: []string{},
		},
		{
			name:     "a formula holding an ask block's opening line",
			markdown: "$$\n" + ask("phantom") + "$$\n\n" + ask("real"),
			math:     []string{"real"}, base: []string{"phantom", "real"},
		},
		{
			name:     "a formula that interrupts a paragraph",
			markdown: "Some text.\n$$\n~~~\n$$\n\n" + ask("after"),
			math:     []string{"after"}, base: []string{},
		},
		{
			name:     "a formula closed only by a run of dollars at least as long as its opener's",
			markdown: "$$$\n$$\n" + ask("hidden") + "$$$\n\n" + ask("shown"),
			math:     []string{"shown"}, base: []string{"hidden", "shown"},
		},
		{
			name:     "a formula whose run of dollars four columns in closes nothing",
			markdown: "$$\n    $$\n" + ask("hidden") + "$$\n\n" + ask("shown"),
			math:     []string{"shown"}, base: []string{"hidden", "shown"},
		},
		{
			name:     "a formula opened with spaces after its dollars and within three columns",
			markdown: "   $$  \n~~~\n  $$\t\n\n" + ask("after"),
			math:     []string{"after"}, base: []string{},
		},
		{
			name:     "a formula in a quote that ends",
			markdown: "> $$\n> ~~~\n\n" + ask("after"),
			math:     []string{"after"}, base: []string{"after"},
		},
		{
			name:     "a formula in a list item before an ask block in the item",
			markdown: "- $$\n  ~~~\n  $$\n\n  :::ask{#after}\n  Which?\n  :::\n",
			math:     []string{"after"}, base: []string{},
		},
		{
			name:     "a run of dollars with text after it opens no formula",
			markdown: "$$ x $$\n~~~\n" + ask("hidden"),
			math:     []string{}, base: []string{},
		},
		{
			name:     "a lone dollar opens no formula",
			markdown: "$\n~~~\n$\n\n" + ask("hidden"),
			math:     []string{}, base: []string{},
		},
		{
			name:     "a run of dollars four columns in opens no formula",
			markdown: "Text.\n\n    $$\n\n" + ask("after"),
			math:     []string{"after"}, base: []string{"after"},
		},
	}
	var cases []questionBlocksMathCase
	for _, document := range documents {
		cases = append(cases,
			questionBlocksMathCase{Name: document.name + ", read in the math grammar", Markdown: document.markdown, Math: true, IDs: document.math},
			questionBlocksMathCase{Name: document.name + ", read in the base grammar", Markdown: document.markdown, Math: false, IDs: document.base})
	}
	return cases
}

// QuestionBlocks reads a display formula's dollar fence as the math read does (mathBlockParser):
// in a version stamped for the math grammar, a formula whose source holds a `~~~` line hides no
// ask block after it, and one whose source holds an ask block's opening line opens no ask block;
// in the base grammar each reads as it always has. A run of dollars that opens no formula in the
// parser opens none in the scanner. Each case's ids are the ask blocks ParseRendered reads in the
// case's grammar, and packages/contracts' readAskBlocks is held to the same file.
func TestQuestionBlocksReadADollarFenceAsTheMathReadDoes(t *testing.T) {
	cases := questionBlocksMathCases()
	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			tree, err := ParseRendered(test.Markdown, test.Math)
			if err != nil {
				t.Fatalf("ParseRendered refuses the markdown: %v", err)
			}
			if parsed := askIDsOf(tree); !slices.Equal(parsed, test.IDs) {
				t.Fatalf("ParseRendered with math %t reads the ask blocks %q, want %q", test.Math, parsed, test.IDs)
			}
			if scanned := questionBlockIDs(QuestionBlocks(test.Markdown, test.Math)); !slices.Equal(scanned, test.IDs) {
				t.Errorf("QuestionBlocks with math %t reads the ask blocks %q, want %q", test.Math, scanned, test.IDs)
			}
		})
	}
	holdBrowsersFile(t, filepath.Join("testdata", "question-blocks-math.json"), cases)
}
