package pmdoc

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// mentionsSyntaxCases are the shapes whose code contexts and links the mentions reader takes from
// a syntax tree, written where a strict read and the mentions reader's own read could part: inside
// typed blocks, beside raw-HTML-like text, after a bare typed-block opener, in tables, lists,
// quotes and footnotes, and across line-ending styles.
var mentionsSyntaxCases = []namedMarkdown{
	{name: "code span beside a key", markdown: "See `LINUX-1` and LINUX-2 and dispatch://DOC-1.\n"},
	{name: "double backtick span", markdown: "A ``code ` span`` then dispatch://DOC-2.\n"},
	{name: "fenced code", markdown: "Before LINUX-3.\n\n```go\nLINUX-4 in code\n```\n\nAfter dispatch://DOC-3.\n"},
	{name: "indented code", markdown: "Para LINUX-5.\n\n    LINUX-6 indented\n\nEnd.\n"},
	{name: "inline link and title", markdown: "A [link LINUX-7](https://example.test/LINUX-8 \"t LINUX-9\") here.\n"},
	{name: "link to dispatch", markdown: "A [spec](dispatch://LINUX-10/spec) and [id](#abc123).\n"},
	{name: "reference link", markdown: "A [ref][r] and [r] and LINUX-11.\n\n[r]: https://example.test/r\n"},
	{name: "image", markdown: "An ![alt LINUX-12](https://example.test/i.png) then LINUX-13.\n"},
	{name: "autolinks", markdown: "<https://example.test/x> and https://example.test/LINUX-14 and LINUX-15.\n"},
	{name: "emphasis around link", markdown: "**[bold link](https://example.test) LINUX-16** _`LINUX-17`_\n"},
	{name: "nested list", markdown: "- one LINUX-18\n  - two `LINUX-19`\n    - [three](https://example.test)\n"},
	{name: "quote", markdown: "> quoted LINUX-20 `code`\n> [link](https://example.test)\n"},
	{name: "table", markdown: "| a | b |\n| - | - |\n| `LINUX-21` | [x](https://example.test) |\n| LINUX-22 | y |\n"},
	{name: "footnote", markdown: "Text[^1] LINUX-23.\n\n[^1]: Note with `code` and [link](https://example.test).\n"},
	{name: "typed block", markdown: ":::requirement{#r-one}\nThe **requirement** cites LINUX-24 and `code` and [a link](https://example.test).\n:::\n"},
	{name: "typed block with fence", markdown: ":::requirement{#r-two}\n```\nLINUX-25\n```\n:::\n\nAfter LINUX-26.\n"},
	{name: "bare typed opener", markdown: ":::requirement\nNo attributes, LINUX-27 and `code`.\n:::\n"},
	{name: "unknown directive", markdown: ":::nosuch\nLINUX-28 `x`\n:::\n"},
	{name: "html-like text escaped", markdown: "A \\<div\\> then `<b>` and LINUX-29.\n"},
	{name: "soft breaks", markdown: "line one LINUX-30\nline two `code`\nline three [l](https://example.test)\n"},
	{name: "crlf", markdown: "Para LINUX-31 `x`\r\n\r\n```\r\nLINUX-32\r\n```\r\n"},
	{name: "lone cr", markdown: "Para LINUX-33 `x`\r\rNext [l](https://example.test)\r"},
	{name: "u+0085", markdown: "Para\u0085LINUX-34 `x` [l](https://example.test)\n"},
	{name: "front matter", markdown: "---\ntitle: LINUX-35\n---\n\nBody `LINUX-36`.\n"},
	{name: "heading and rule", markdown: "# Heading LINUX-37 `x`\n\n---\n\nSetext LINUX-38\n---\n"},
	{name: "task list", markdown: "- [ ] task LINUX-39 `x`\n- [x] done [l](https://example.test)\n"},
}

// TestTheStrictReadBackSyntaxGivesTheMentionsReaderItsOwnFacts: for every corpus document and
// each shape above, the code contexts and links the mentions reader takes from the strict
// read-back's syntax tree (WrittenReadBack.Syntax, ParseRenderingWithSyntax) are the ones it takes
// from its own read (text.ReadSyntax), wherever the strict read answers a tree. This is the
// comparison that lets an upload's reference index take the read-back's tree rather than read its
// markdown a second time; a text the strict reader refuses has no read-back tree to take.
func TestTheStrictReadBackSyntaxGivesTheMentionsReaderItsOwnFacts(t *testing.T) {
	withoutSharedReads(t)
	cases := append(append([]namedMarkdown{}, corpusMarkdown(t)...), mentionsSyntaxCases...)
	var compared, refused int
	for _, row := range cases {
		_, tree, err := ParseRenderingWithSyntax(row.markdown)
		if err != nil {
			refused++
			t.Logf("COMPARE %s: the strict reader refuses it (%v), so there is no read-back tree", row.name, firstLine(err.Error()))
			continue
		}
		fromStrict, strictErr := text.SyntaxOf(row.markdown, tree)
		own, ownErr := text.ReadSyntax(row.markdown)
		if strictErr != nil || ownErr != nil {
			t.Errorf("%s: the strict tree's facts answered %v and the mentions read %v", row.name, strictErr, ownErr)
			continue
		}
		compared++
		if !reflect.DeepEqual(fromStrict, own) {
			t.Errorf("%s: the strict read-back's tree gives\n\t%+v\nwant the mentions reader's own\n\t%+v", row.name, fromStrict, own)
		}
	}
	t.Logf("COMPARE identical facts expected on %d texts; %d texts the strict reader refuses", compared, refused)
	if compared == 0 {
		t.Fatal("no text was compared")
	}

	t.Run("control: a dropped code range makes the comparison differ", func(t *testing.T) {
		const sample = "See `LINUX-1` and LINUX-2.\n"
		_, strictTree, err := ParseRenderingWithSyntax(sample)
		if err != nil {
			t.Fatalf("parse control sample: %v", err)
		}
		broken, err := cloneSyntax(strictTree)
		if err != nil {
			t.Fatalf("clone control tree: %v", err)
		}
		dropInlineCode(broken)
		fromBroken, err := text.SyntaxOf(sample, broken)
		if err != nil {
			t.Fatalf("facts of broken tree: %v", err)
		}
		own, err := text.ReadSyntax(sample)
		if err != nil {
			t.Fatalf("mentions read of control sample: %v", err)
		}
		if reflect.DeepEqual(fromBroken, own) {
			t.Errorf("control: dropping the inlineCode node still matched %+v", own)
		}
	})
}

func dropInlineCode(node *SyntaxNode) {
	kept := node.Children[:0]
	for index := range node.Children {
		if node.Children[index].Type == "inlineCode" {
			continue
		}
		dropInlineCode(&node.Children[index])
		kept = append(kept, node.Children[index])
	}
	node.Children = kept
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
