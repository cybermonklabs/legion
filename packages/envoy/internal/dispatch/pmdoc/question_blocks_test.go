package pmdoc

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// askBlockScannerCase is one row of testdata/ask-block-scanner.json, the corpus of the readers of a
// document's ask blocks: this package's QuestionBlocks and packages/envoy-client's questionBlocks
// (src/markdown.ts), both over the one Markdown engine, whose test reads the same file. A row is a
// document (Lines, joined by line feeds), the ids of the ask blocks that open in it (IDs), and the
// rule it holds (Why). Pmdoc says whether Parse holds the row too: the rows it parses without
// refusing the document (a block with a body and a closing fence) are held to the ask blocks it
// reads, and the others, openers with no body that a reader reads and the parser refuses in a
// write, to the readers alone.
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
// no typed block opens at the document's level (frontmatterAttempt). A document that starts with a
// byte order mark is read as the document without it, as Parse reads it: an ask block opened on
// the first line behind the mark opens, and front matter behind it is front matter. A second mark
// is the first line's first character, so the line behind two marks opens no block and no front
// matter.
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
				tree, err := Parse(markdown)
				if err != nil {
					t.Fatalf("pmdoc refuses the markdown: %v", err)
				}
				var parsed []string
				Walk(tree, func(node *Node) bool {
					if node.Type == "ask" {
						parsed = append(parsed, node.ID())
					}
					return true
				})
				if !slices.Equal(parsed, test.IDs) {
					t.Fatalf("pmdoc reads the ask blocks %q, want %q", parsed, test.IDs)
				}
			}
			var scanned []string
			blocks, err := QuestionBlocks(markdown)
			if err != nil {
				t.Fatalf("QuestionBlocks: %v", err)
			}
			for _, block := range blocks {
				scanned = append(scanned, block.ID)
			}
			if !slices.Equal(scanned, test.IDs) {
				t.Errorf("QuestionBlocks reads the ask blocks %q, want %q (%s)", scanned, test.IDs, test.Why)
			}
		})
	}
}

// A read of question blocks the Markdown engine fails answers the engine's error and no blocks,
// never an empty list a caller would take for a text holding no question.
func TestQuestionBlocksAnswerTheEnginesError(t *testing.T) {
	// Not parallel: FailQuestionBlocksForTest changes what every reader of the process reads.
	t.Cleanup(FailQuestionBlocksForTest(mdengine.ErrCPULimit))
	blocks, err := QuestionBlocks(":::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n:::\n")
	if !errors.Is(err, mdengine.ErrCPULimit) || blocks != nil {
		t.Fatalf("QuestionBlocks = %v, %v, want no blocks and the engine's ErrCPULimit", blocks, err)
	}
}
