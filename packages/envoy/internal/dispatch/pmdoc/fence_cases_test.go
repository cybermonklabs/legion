package pmdoc

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/excerpt"
	"github.com/sjawhar/envoy/internal/dispatch/text/fencecases"
)

const fenceCaseAsk = ":::ask{#q1}"

var fenceCasePadding = strings.Repeat("padding ", excerpt.SearchSnippetWords+1) + "\n\n"

func TestQuestionBlocksAndSearchSnippetsReadTheFenceCases(t *testing.T) {
	t.Parallel()
	asks, snippets := 0, 0
	for _, c := range fencecases.Read(t, "../text/testdata/cases/fences.json") {
		lines := c.Lines
		line := lines[c.Line]
		tree, err := Parse(c.Text)
		if errors.Is(err, ErrBlockHTML) {
			tree, err = ReadForDisplay(c.Text, DisplayLatest), nil
		}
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
		shown := node.Text
		if html, ok := node.Attrs.Core.(HTMLAttrs); ok {
			shown = html.Value.Value()
		}
		if content != "" && strings.Contains(shown, content) {
			prose = true
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(tree)
	return code, prose, blocks
}
