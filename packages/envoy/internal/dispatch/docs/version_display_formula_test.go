package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// displayFormulaSources is the source of each display formula of rendering, read back in the math
// grammar.
func displayFormulaSources(t *testing.T, rendering string) []string {
	t.Helper()
	tree, err := pmdoc.ParseRendered(rendering, true)
	if err != nil {
		t.Fatalf("read the rendering %q back in the math grammar: %v", rendering, err)
	}
	var sources []string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "math_block" {
			sources = append(sources, pmdoc.MathSource(node))
		}
		return true
	})
	return sources
}

// A version stamped in the math grammar whose display formula holds a CR, alone or before a line
// feed, is read with blocks (VersionRenderingBlocks, and VersionAskedText with blocks) into a
// rendering whose display formula holds exactly the source the version's own read gives, each CR
// included, as a read without blocks serves the stored bytes: at the top level, in a tight list
// item and in a quote.
func TestAVersionReadWithBlocksKeepsEachCarriageReturnOfItsDisplayFormula(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	stamp := pmdoc.MathRendererVersion
	// The dollar fences and sources of pmdoc's mathFenceEndingRows (their Written and Source),
	// which both writers write and both readers read back as that source.
	verbs := "|\\verb* =|b:/ \\\\\\text{\n\\alphaa\\verb*|\\+|\\verb %: \\verb*V$aV\\verb\r%"
	rows := []struct{ name, stored, source string }{
		{"line feeds", "$$\na\nb\n$$\n", "a\nb"},
		{"a cr lf inside", "$$\na\r\nb\n$$\n", "a\r\nb"},
		{"a cr at the end", "$$\na\r\n$$\n", "a\r"},
		{"a comment and a verb", "$$\n%c\nb\\verb}\\!%%}\n$$\n", "%c\nb\\verb}\\!%%}"},
		{"verbs and a lone cr", "$$\n" + verbs + "\n$$\n", verbs},
	}
	// A display formula whose source holds a CR LF, in a tight list item and in a quote, written
	// by the renderer that stores a version in the math grammar; its source is what the writer's
	// own read-back of that text gives.
	for _, container := range []struct{ name, markdown string }{
		{"tight list item", "- Item\n  $$\n  X\n  $$\n- Next\n"},
		{"quote", "> $$\n> X\n> $$\n"},
	} {
		tree, err := pmdoc.ParseRendered(container.markdown, true)
		if err != nil {
			t.Fatalf("read the %s template %q: %v", container.name, container.markdown, err)
		}
		formulas := 0
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "math_block" && pmdoc.MathSource(node) == "X" {
				node.Children = []*pmdoc.Node{{Type: "text", Text: "a\r\nb"}}
				formulas++
			}
			return true
		})
		if formulas != 1 {
			t.Fatalf("the %s template %q holds %d display formulas whose source is X, want one", container.name, container.markdown, formulas)
		}
		stored, math, err := pmdoc.RenderWritingMath(tree)
		if err != nil || !math {
			t.Fatalf("write the %s holding a cr lf body: %q in math=%t (%v), want the math grammar", container.name, stored, math, err)
		}
		sources := displayFormulaSources(t, stored)
		if len(sources) != 1 || !strings.Contains(sources[0], "\r\n") {
			t.Fatalf("the writer writes the %s as %q, which reads back the display sources %q, want one holding a cr lf", container.name, stored, sources)
		}
		rows = append(rows, struct{ name, stored, source string }{"a cr lf inside, in a " + container.name, stored, sources[0]})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := []string{row.source}
			rendering, _, _, err := VersionRenderingBlocks(row.stored, &stamp)
			if err != nil {
				t.Fatalf("VersionRenderingBlocks(%q): %v", row.stored, err)
			}
			if got := displayFormulaSources(t, rendering); !slices.Equal(got, want) {
				t.Errorf("VersionRenderingBlocks reads the version %q as %q, whose display sources are %q, want %q", row.stored, rendering, got, want)
			}
			text, err := service.VersionAskedText(context.Background(), artifactID, row.stored, &stamp, true, false)
			if err != nil {
				t.Fatalf("VersionAskedText(%q) with blocks: %v", row.stored, err)
			}
			if got := displayFormulaSources(t, text.Markdown); !slices.Equal(got, want) {
				t.Errorf("VersionAskedText with blocks reads the version %q as %q, whose display sources are %q, want %q", row.stored, text.Markdown, got, want)
			}
		})
	}
}
