package pmdoc

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// A code span that begins a line opens with its fence at the line's start. Where the fence is
// three or more backticks and the code's first line holds no backtick, a line ending in the code
// leaves that first line as a fenced code block's opening, so the paragraph and every block after
// it read as code. Each row's paragraph must read back with its whole code span in it.
func TestCodeSpanThatBeginsALineDoesNotOpenAFencedCodeBlock(t *testing.T) {
	t.Parallel()
	contexts := []struct{ name, template string }{
		{"top level", "`probe`\n\nnext\n"},
		{"quote", "> `probe`\n\nnext\n"},
		{"list item", "1. `probe`\n\nnext\n"},
		{"footnote", "x[^1]\n\n[^1]: `probe`\n\n    next\n"},
		{"after a hard break", "x\\\n`probe`\n\nnext\n"},
		{"control: after text", "a `probe`\n\nnext\n"},
	}
	values := []string{"b\n```", "b\n\t``", "a\r\n``\r\n", "control: b\nc"}
	for _, context := range contexts {
		for _, value := range values {
			value := strings.TrimPrefix(value, "control: ")
			t.Run(fmt.Sprintf("%s-%q", context.name, value), func(t *testing.T) {
				tree, err := Parse(context.template)
				if err != nil {
					t.Fatal(err)
				}
				Walk(tree, func(n *Node) bool {
					if n.Type == "text" && n.Text == "probe" {
						n.Text = value
					}
					return true
				})
				written, err := Render(tree)
				if err != nil {
					t.Fatal(err)
				}
				back, err := Parse(written)
				if err != nil {
					t.Fatalf("Go refuses its own rendering %q: %v", written, err)
				}
				var codes []string
				Walk(back, func(n *Node) bool {
					for _, mark := range n.Marks {
						if mark.Type == "inlineCode" {
							codes = append(codes, n.Text)
							n.Text = "probe"
						}
					}
					return true
				})
				want, err := Parse(context.template)
				if err != nil {
					t.Fatal(err)
				}
				got, _ := back.JSON()
				if len(codes) != 1 || !back.Equal(want) {
					t.Fatalf("Render() = %q reads as %s, want the paragraph with its one whole code span", written, got)
				}
				// Each line ending reads as itself or, where Go joins it, as a space.
				parts := regexp.MustCompile(`\r\n|\n`).Split(value, -1)
				for i, part := range parts {
					parts[i] = regexp.QuoteMeta(part)
				}
				if !regexp.MustCompile(`^` + strings.Join(parts, `(?:\r\n|\n| )`) + `$`).MatchString(codes[0]) {
					t.Fatalf("Render() = %q reads the code as %q, want %q with only line endings changed to spaces", written, codes[0], value)
				}
			})
		}
	}
}
