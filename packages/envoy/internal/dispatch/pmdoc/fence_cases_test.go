package pmdoc

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// fenceCaseAsk is the ask line a row of the shared fence cases writes, inside code or outside it.
const fenceCaseAsk = ":::ask{#q1}"

// fenceCasePadding stands in front of a row's text for its search snippet: more words than
// ts_headline's window holds (SearchSnippetWords), so the snippet is a cut and not the whole
// source, and a blank line, after which the row's text reads as it does alone.
var fenceCasePadding = strings.Repeat("padding ", SearchSnippetWords+1) + "\n\n"

// TestQuestionBlocksAndSearchSnippetsReadTheFenceCases reads the shared fence cases
// (packages/envoy/internal/dispatch/text/testdata/cases/fences.json, the rule's owner) with the
// package's readers:
//
//   - Parse reads each row's line as the row does: a line in code is the end of a line of a code
//     block node's text, past what its containers and the block's indentation take; a fence line
//     is held by no code block's text and by no text outside code; and a line of prose is the
//     end of no code block's line, and is held by a text outside code or opens an ask block.
//   - QuestionBlocks and Parse each read the row's ask line as an ask block exactly where the line
//     is prose: every ask line of the table that is prose opens its block.
//   - SearchSnippet of a match of a whole line in code, behind more words than the window holds,
//     carries in front of that line the opening line of its block for a fenced block (the row's
//     `fenced` column), and nothing for an indented one, whose first line is code and opens no
//     fence. A line whose text the row writes earlier is not searched for, since the search finds
//     that earlier match, and neither is a row whose text starts with a byte order mark, which
//     the padding in front of it makes an ordinary character.
//
// The test is adapted from cybermonklabs/legion#6887 (INFRA-7366).
func TestQuestionBlocksAndSearchSnippetsReadTheFenceCases(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../text/testdata/cases/fences.json")
	if err != nil {
		t.Fatalf("read the fence cases: %v", err)
	}
	var cases []struct {
		Name   string `json:"name"`
		Text   string `json:"text"`
		Line   int    `json:"line"`
		Reads  string `json:"reads"`
		Fenced bool   `json:"fenced"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d fence cases: %v", len(cases), err)
	}
	asks, snippets := 0, 0
	for _, c := range cases {
		lines := strings.Split(c.Text, "\n")
		if c.Line < 0 || c.Line >= len(lines) {
			t.Fatalf("%s: line %d is no line of %q", c.Name, c.Line, c.Text)
		}
		line := lines[c.Line]
		tree, err := Parse(c.Text)
		if err != nil {
			t.Errorf("%s: Parse(%q) = %v, want it read", c.Name, c.Text, err)
			continue
		}
		code, prose, blocks := fenceCaseReading(tree, line)
		ask := strings.Contains(line, fenceCaseAsk)
		var read bool
		switch c.Reads {
		case "code":
			read = code
		case "opens", "closes":
			read = !code && !prose && blocks > 0
		case "prose":
			read = !code && (prose || ask)
		default:
			t.Fatalf("%s: reads %q, want opens, closes, code or prose", c.Name, c.Reads)
		}
		if !read {
			t.Errorf("%s: Parse(%q) reads line %d (%q) as a code block's line %t, as text outside code %t, with %d code blocks; want it %s",
				c.Name, c.Text, c.Line, line, code, prose, blocks, c.Reads)
		}

		if ask {
			asks++
			if strings.Count(c.Text, fenceCaseAsk) != 1 {
				t.Fatalf("%s: %q writes %s more than once", c.Name, c.Text, fenceCaseAsk)
			}
			parsed := false
			Walk(tree, func(node *Node) bool {
				parsed = parsed || node.Type == "ask" && node.ID() == "q1"
				return true
			})
			scanned := slices.Contains(QuestionBlocks(c.Text), QuestionBlock{ID: "q1"})
			if want := c.Reads == "prose"; parsed != want || scanned != want {
				t.Errorf("%s: Parse(%q) reads the ask block q1 %t, QuestionBlocks %t; want %t, the line %s", c.Name, c.Text, parsed, scanned, want, c.Reads)
			}
		}

		// The padding stands in front of the row's text, so a byte order mark the text starts with
		// stands mid-document there, where it is an ordinary character and opens no fence: its
		// row says nothing of the padded source, and the snippet arm reads none of them.
		if c.Reads != "code" || strings.HasPrefix(c.Text, "\ufeff") {
			continue
		}
		source := fenceCasePadding + c.Text
		start := len(fenceCasePadding)
		for _, before := range lines[:c.Line] {
			start += len(before) + 1
		}
		if strings.Index(source, line) != start {
			continue
		}
		snippets++
		headline := snippetStart + line + snippetStop
		got := SearchSnippet(headline, source, snippetStart, snippetStop, DisplayLatest).Markdown
		if c.Fenced {
			if fence, ok := strings.CutSuffix(got, "\n"+headline); !ok || !slices.Contains(lines[:c.Line], fence) {
				t.Errorf("%s: SearchSnippet of line %d (%q) of %q = %q, want the fenced block's opening line in front of it", c.Name, c.Line, line, c.Text, got)
			}
		} else if got != headline {
			t.Errorf("%s: SearchSnippet of line %d (%q) of %q = %q, want %q: an indented block opens no fence", c.Name, c.Line, line, c.Text, got, headline)
		}
	}
	if asks == 0 || snippets == 0 {
		t.Fatalf("the fence cases hold %d ask lines and %d lines in code a search finds, want some of each", asks, snippets)
	}
}

// fenceCaseReading is how tree, which Parse read from a text, reads line, one line of that text:
// code is whether a line of a code block node's text is its end, past what the line's containers
// and the block's indentation take (spaces, tabs, a quote's `>` and a list item's marker); prose
// is whether a text node outside every code block holds what the line holds past those; and
// blocks is how many code block nodes the tree holds.
func fenceCaseReading(tree *Node, line string) (code, prose bool, blocks int) {
	const containers = " \t>-+*0123456789.)"
	content := strings.TrimLeft(line, containers)
	var visit func(node *Node)
	visit = func(node *Node) {
		if node.Type == "code_block" {
			blocks++
			var held strings.Builder
			for _, child := range node.Children {
				held.WriteString(child.Text)
			}
			for _, codeLine := range strings.Split(held.String(), "\n") {
				if prefix, ok := strings.CutSuffix(line, codeLine); ok && strings.TrimSpace(codeLine) != "" &&
					strings.Trim(prefix, containers) == "" {
					code = true
				}
			}
			return
		}
		if node.Type == "text" && content != "" && strings.Contains(node.Text, content) {
			prose = true
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(tree)
	return code, prose, blocks
}
