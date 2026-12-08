package pmdoc

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// A long opening fence must share its line with a backtick from the code. Joining only the first
// line ending is insufficient when several harmless lines precede that backtick. Ordinary text
// before the span keeps the opening fence from opening a block and must keep those line endings.
func TestCodeSpanOpeningFenceJoinsTheLinesBeforeItsFirstBacktick(t *testing.T) {
	t.Parallel()
	for _, context := range []struct{ name, template, want string }{
		{"line start", "`probe`\n\nnext\n", "``` b c d`` ```\n\nnext\n"},
		{"hard break", "x\\\n`probe`\n\nnext\n", "x\\\n``` b c d`` ```\n\nnext\n"},
		{"nested quote", "1. > `probe`\n\nnext\n", "1. > ``` b c d`` ```\n\nnext\n"},
		{"text control", "a `probe`\n\nnext\n", "a ``` b\nc\nd`` ```\n\nnext\n"},
	} {
		for _, eol := range []string{"\n", "\r\n"} {
			t.Run(context.name+"/"+strings.ReplaceAll(eol, "\n", "LF"), func(t *testing.T) {
				tree, err := Parse(context.template)
				if err != nil {
					t.Fatal(err)
				}
				Walk(tree, func(node *Node) bool {
					if HasMark(node, "inlineCode") {
						node.Text = "b" + eol + "c" + eol + "d``"
					}
					return true
				})
				want := context.want
				if context.name == "text control" {
					want = strings.Replace(want, "b\nc\nd", "b"+eol+"c"+eol+"d", 1)
				}
				markdown, written, err := renderedTree(tree)
				if err != nil {
					t.Fatal(err)
				}
				if markdown != want {
					t.Fatalf("Render() = %q, want %q", markdown, want)
				}
				back, err := Parse(markdown)
				if err != nil || !back.Equal(written) {
					t.Fatalf("%q reads back differently from the written paragraph and following block: %v", markdown, err)
				}
			})
		}
	}
}

// The browser's literal bytes and expected code text are shared with the Bun test. The fixture
// includes all opening-fence failures, soft-break controls, nested containers and following blocks.
func TestCodeSpanBrowserOpeningFencesKeepTheirParagraphs(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/code-span-opening-lines.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name, Template, Markdown, Code string
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run(row.Name, func(t *testing.T) {
			want, err := Parse(row.Template)
			if err != nil {
				t.Fatal(err)
			}
			Walk(want, func(node *Node) bool {
				if HasMark(node, "inlineCode") {
					node.Text = row.Code
				}
				return true
			})
			back, err := Parse(row.Markdown)
			if err != nil {
				t.Fatalf("Go refuses the browser's bytes %q: %v", row.Markdown, err)
			}
			if !back.Equal(want) {
				got, _ := back.JSON()
				expected, _ := want.JSON()
				t.Fatalf("Go reads %q as %s, want %s", row.Markdown, got, expected)
			}
		})
	}
}
