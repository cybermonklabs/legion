package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

// The tokenizer reads a no-break space before a typed-looking opener as text, even at its
// nesting bound. Keep the literal code-span bytes at both depths, using the corpus's fences
// rather than another copy of its 32-deep Markdown shape.
func TestCodeSpanTypedDepthKeepsNonBreakingSpaceBytes(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("testdata/corpus/typed-blocks-nested-32-deep.md")
	if err != nil {
		t.Fatal(err)
	}
	sections := strings.Split(string(raw), "\n\n")
	if len(sections) != 3 {
		t.Fatalf("32-deep corpus has %d sections, want introduction, nested blocks and ending", len(sections))
	}
	before, after, found := strings.Cut(sections[1], "\na\n")
	if !found {
		t.Fatal("32-deep corpus has no innermost paragraph a")
	}
	openings, closings := strings.Split(before, "\n"), strings.Split(after, "\n")
	if len(openings) != 32 || len(closings) != 32 {
		t.Fatalf("32-deep corpus has %d openers and %d closers, want 32 each", len(openings), len(closings))
	}
	atDepth := func(depth int, paragraph string) string {
		return strings.Join(openings[32-depth:], "\n") + "\n" + paragraph + strings.Join(closings[:depth], "\n") + "\n"
	}

	for _, row := range []struct {
		depth     int
		value     string
		paragraph string
	}{
		{31, "b\n\u00a0:::requirement{#r}\n  |", "a `b\n\u00a0:::requirement{#r}\n  |`\n"},
		{32, "b\n\u00a0:::requirement{#r}\n  |", "a `b\n\u00a0:::requirement{#r}\n  |`\n"},
	} {
		t.Run(fmt.Sprintf("depth-%d", row.depth), func(t *testing.T) {
			doc, err := Parse(atDepth(row.depth, "a `probe`\n"))
			if err != nil {
				t.Fatal(err)
			}
			Walk(doc, func(node *Node) bool {
				if node.Type == "text" && node.Text == "probe" {
					node.Text = row.value
				}
				return true
			})
			want := atDepth(row.depth, row.paragraph)
			written, err := Render(doc)
			if err != nil {
				t.Fatal(err)
			}
			if written != want {
				t.Fatalf("Render() = %q, want literal bytes %q", written, want)
			}
			for _, reader := range blockMarkdownReaders() {
				back, err := reader.parse(want)
				if err != nil {
					t.Fatalf("%s refuses literal code bytes: %v", reader.name, err)
				}
				if !back.Equal(doc) {
					got, _ := back.JSON()
					t.Fatalf("%s = %s, want the same %d typed blocks and code value %q", reader.name, got, row.depth, row.value)
				}
			}
		})
	}

	t.Run("real-33rd-opener", func(t *testing.T) {
		markdown, err := os.ReadFile("testdata/corpus-errors/typed-blocks-nested-33-deep.md")
		if err != nil {
			t.Fatal(err)
		}
		const refusal = "line 33 opens a typed block inside 32 typed blocks; a document nests at most 32 typed blocks"
		for _, reader := range blockMarkdownReaders() {
			_, err := reader.parse(string(markdown))
			if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
				t.Errorf("%s of a real 33rd opener: %v, want ErrSchema saying %q", reader.name, err, refusal)
			}
		}
	})
}
