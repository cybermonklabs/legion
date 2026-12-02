package pmdoc

import (
	"slices"
	"testing"
)

// QuestionBlocks reads an ask block only where the parser opens one, and each case holds its want
// to Parse of its markdown too. A backslash in a footnote's label escapes the `]` after it, as the
// renderer writes a label that holds one (escapeFootnoteLabel), so a block or a
// fence written on that label's line opens there, and the definition's later blocks stand four
// columns in, as the renderer writes them. A label of a form feed is a label: goldmark's white
// space is the space, the tab and the line endings alone. A line four columns or more past its
// containers opens no block: it is indented code. A later line of a paragraph there, an inline
// code span's among them, can open no block either, but a write refuses such a line, so no
// version holds one. After a front-matter opener that no line closes, no typed block opens at the
// document's level (frontmatterAttempt).
func TestQuestionBlocksReadTheAskBlocksPmdocReads(t *testing.T) {
	for _, test := range []struct {
		name, markdown string
		want           []string
	}{
		{
			name:     "a block opened on the line of a footnote label that holds an escaped bracket",
			markdown: "See.[^a\\]b]\n\n[^a\\]b]: :::ask{#noted}\n    Which?\n    :::\n",
			want:     []string{"noted"},
		},
		{
			name:     "a fence opened on the line of a footnote label that holds an escaped bracket",
			markdown: "See.[^a\\]b]\n\n[^a\\]b]: ```\n    :::ask{#fenced}\n    ```\n\n:::ask{#after}\nWhich?\n:::\n",
			want:     []string{"after"},
		},
		{
			name:     "a later block of a footnote four columns in, after a fence the label's line opened",
			markdown: "See.[^a\\]b]\n\n[^a\\]b]: ```\n    code\n    ```\n\n    :::ask{#later}\n    Which?\n    :::\n",
			want:     []string{"later"},
		},
		{
			name:     "a later block of a footnote four columns in",
			markdown: "See.[^n]\n\n[^n]: Note.\n\n    :::ask{#plain}\n    Which?\n    :::\n",
			want:     []string{"plain"},
		},
		{
			name:     "a block opened on the line of a footnote label that holds only a form feed",
			markdown: "See.[^\f]\n\n[^\f]: :::ask{#x}\n    Which?\n    :::\n",
			want:     []string{"x"},
		},
		{
			name:     "a line of indented code",
			markdown: "Intro.\n\n    :::ask{#indented}\n    Which?\n    :::\n",
		},
		{
			name:     "a line four columns past a quote's marker or a list item's",
			markdown: ">     :::ask{#quoted}\n\n-     :::ask{#listed}\n",
		},
		{
			name:     "a line after a front-matter opener that no line closes",
			markdown: "---\n:::ask{#unclosed}\nWhich?\n:::\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := Parse(test.markdown)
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
			if !slices.Equal(parsed, test.want) {
				t.Fatalf("pmdoc reads the ask blocks %q, want %q", parsed, test.want)
			}
			var scanned []string
			for _, block := range QuestionBlocks(test.markdown) {
				scanned = append(scanned, block.ID)
			}
			if !slices.Equal(scanned, test.want) {
				t.Errorf("QuestionBlocks reads the ask blocks %q, want %q as pmdoc reads them", scanned, test.want)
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
				if span.Block || span.Fenced {
					t.Errorf("the range %d-%d is marked a code block or a fence, want neither", span.Start, span.End)
				}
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
