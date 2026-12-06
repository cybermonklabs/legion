package pmdoc

//ci:reads packages/envoy/internal/dispatch/pmdoc/testdata/ask-block-scanner.json `packages/envoy/internal/dispatch/pmdoc/question_blocks_test.go#TestQuestionBlocksReadTheAskBlocksPmdocReads` reads it at testdata/ask-block-scanner.json: the corpus of the two block scanners, which `packages/contracts/src/dispatch-block-ref.test.ts` reads as well

import (
	"encoding/json"
	"os"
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
// no typed block opens at the document's level (frontmatterAttempt).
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
					if id, _ := node.Attrs[BlockIDAttr].(string); node.Type == "ask" {
						parsed = append(parsed, id)
					}
					return true
				})
				if !slices.Equal(parsed, test.IDs) {
					t.Fatalf("pmdoc reads the ask blocks %q, want %q", parsed, test.IDs)
				}
			}
			var scanned []string
			for _, block := range QuestionBlocks(markdown) {
				scanned = append(scanned, block.ID)
			}
			if !slices.Equal(scanned, test.IDs) {
				t.Errorf("QuestionBlocks reads the ask blocks %q, want %q (%s)", scanned, test.IDs, test.Why)
			}
		})
	}
}

// AnswerAttributeSpans gives the byte range of the `selected` and `answer` value of every ask
// opener the same block scan opens, in byte order, so a reader of the markdown can drop each
// mention written in one of them (refs.DocumentIndexed). A value of no bytes writes no range,
// no mention falling in one; a block of another type writes none whatever it carries; and an
// opener a fence or indented code swallows is no opener at all. An id the document declares
// twice writes a range for each of its openers, where QuestionBlocks keeps the first alone.
func TestAnswerAttributeSpansGiveTheAnswersWordsOfEveryAskOpener(t *testing.T) {
	for _, test := range []struct {
		name, markdown string
		want           []string
	}{
		{
			name:     "both of an answered block's words, in the order the line writes them",
			markdown: ":::ask{#q1 state=\"answered\" selected=\"[&#x22;REST&#x22;]\" answer=\"Ship CORE-1 first.\"}\nWhich?\n:::\n",
			want:     []string{"[&#x22;REST&#x22;]", "Ship CORE-1 first."},
		},
		{
			name:     "the answer written before the selection",
			markdown: ":::ask{#q1 answer=\"Ship CORE-1.\" selected=\"[]\"}\nWhich?\n:::\n",
			want:     []string{"Ship CORE-1.", "[]"},
		},
		{
			name:     "an empty value, which no mention falls in",
			markdown: ":::ask{#q1 answer=\"\" selected=\"[&#x22;A&#x22;]\"}\nWhich?\n:::\n",
			want:     []string{"[&#x22;A&#x22;]"},
		},
		{
			name:     "an opener after front matter, whose lines open nothing",
			markdown: "---\ntitle: A plan\n---\n\n:::ask{#q1 answer=\"After CORE-1.\"}\nWhich?\n:::\n",
			want:     []string{"After CORE-1."},
		},
		{
			name:     "an opener inside a quote, then one at the document's level",
			markdown: "> :::ask{#q1 answer=\"First CORE-1.\"}\n> Which?\n> :::\n\n:::ask{#q2 answer=\"Second CORE-2.\"}\nWhich?\n:::\n",
			want:     []string{"First CORE-1.", "Second CORE-2."},
		},
		{
			name:     "one id declared twice, each opener writing its own range",
			markdown: ":::ask{#q1 answer=\"One CORE-1.\"}\nA\n:::\n\n:::ask{#q1 answer=\"Two CORE-2.\"}\nB\n:::\n",
			want:     []string{"One CORE-1.", "Two CORE-2."},
		},
		{
			name:     "a block of another type carrying the same attributes",
			markdown: ":::plan_task{#t1 answer=\"Not an ask.\" selected=\"[]\"}\nText\n:::\n",
		},
		{
			name:     "an opener written inside a fence, which is code",
			markdown: "```\n:::ask{#q1 answer=\"Shown, not written.\"}\n```\n",
		},
		{
			name:     "a line of indented code",
			markdown: "Intro.\n\n    :::ask{#q1 answer=\"Shown, not written.\"}\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var read []string
			for _, span := range AnswerAttributeSpans(test.markdown) {
				if span.Start < 0 || span.End > len(test.markdown) || span.Start >= span.End {
					t.Fatalf("the range %d-%d is no range of the markdown, whose length is %d", span.Start, span.End, len(test.markdown))
				}
				read = append(read, test.markdown[span.Start:span.End])
			}
			if !slices.Equal(read, test.want) {
				t.Fatalf("AnswerAttributeSpans reads %q, want %q", read, test.want)
			}
		})
	}
}
