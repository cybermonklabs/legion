package pmdoc

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

type askBlockScannerCase struct {
	Name  string   `json:"name"`
	Why   string   `json:"why"`
	Pmdoc bool     `json:"pmdoc"`
	Lines []string `json:"lines"`
	IDs   []string `json:"ids"`
}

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
// mention written in one of them (refs.DocumentIndexed). A value of no bytes writes no range, no
// mention falling in one; a block of another type writes none whatever it carries; and an opener a
// fence or indented code swallows is no opener at all. An id the document declares twice writes a
// range for each of its openers, where QuestionBlocks keeps the first alone. A leading byte order
// mark, which the scan reads past, still counts in the ranges, which index the markdown as given.
// The cases are cybermonklabs/legion#6887's, with the byte order mark's added.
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
			name:     "an opener after a byte order mark",
			markdown: "\ufeff:::ask{#q1 answer=\"Marked CORE-1.\"}\nWhich?\n:::\n",
			want:     []string{"Marked CORE-1."},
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

func TestWithoutAskStateIsTheTextDispatchWritesForAskBlocksWithNoState(t *testing.T) {
	const bare = "Intro.\n\n:::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich?\n\n- A: One.\n:::\n\n" +
		"> :::ask{#q2 urgency=\"high\" multiple=\"true\"}\n> Which?\n> :::\n\n" +
		"```\n:::ask{#q3 state=\"answered\" answered_by=\"alice\"}\n```\n\n" +
		":::decision{#d1 replaced=\"false\"}\nThe words state=\"answered\" stay.\n:::\n"
	tree, err := ParseRendering(bare)
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	Walk(tree, func(node *Node) bool {
		if TypeWaitsOnPerson(node.Type) {
			ask := AskOf(node)
			ask.SetState(AskStateAnswered)
			ask.SetAnsweredBy(`alice "the \ first" <a&b>`)
			ask.SetAnsweredAt("2026-12-01T10:00:00Z")
			ask.SetSelected([]string{"A"})
			ask.SetAnswer("")
			ask.SetCopiedFrom("3bd9c1cc-463e-4926-b80f-547a64560898")
			ask.SetCopiedFromDocument("dispatch://CORE-1/spec")
		}
		return true
	})
	stated, err := Render(tree)
	if err != nil {
		t.Fatalf("render the document: %v", err)
	}
	for name := range map[string]bool{"state": true, "answered_by": true, "answered_at": true, "selected": true, "answer": true, "copied_from": true, "copied_from_document": true} {
		if got := strings.Count(stated, " "+name+`="`); got < 2 {
			t.Fatalf("the rendering writes %s on %d openers, so nothing here is tested:\n%s", name, got, stated)
		}
	}
	if got := WithoutAskState(stated); got != bare {
		t.Errorf("WithoutAskState reads\n%s\nwant\n%s", got, bare)
	}
	if got := WithoutAskState("\ufeff" + stated); got != "\ufeff"+bare {
		t.Errorf("after a byte order mark WithoutAskState reads\n%s\nwant\n%s", got, "\ufeff"+bare)
	}
	if got := WithoutAskState(bare); got != bare {
		t.Errorf("WithoutAskState of a text with no state reads\n%s\nwant the text as it was", got)
	}
}
