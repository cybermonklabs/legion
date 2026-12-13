package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type renderSample struct {
	name string
	doc  *Node
}

const renderSampleSeed, renderSampleGenerated = 9324, 3000

func renderSampleCode(text string, marks ...string) *Node {
	node := &Node{Type: "text", Text: text, Marks: []Mark{{Type: "inlineCode"}}}
	for _, mark := range marks {
		node.Marks = append(node.Marks, Mark{Type: mark})
	}
	return node
}

// renderSamples is the recorded comparison set: seeded paragraphs that mix code, marks, links and
// punctuation the escape rules handle, reviewer and edge shapes, the fixtures and the corpus. The
// seed, order and counts are part of the record, so the set is built here rather than at each use.
func renderSamples(t *testing.T) []renderSample {
	t.Helper()
	rng := rand.New(rand.NewPCG(renderSampleSeed, 0xc5fe896))
	var samples []renderSample
	add := func(name string, children ...*Node) {
		samples = append(samples, renderSample{name, &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: children}}}})
	}
	pieces := []string{"a", "b", " ", "  ", "\n", "`", "``", "```", "````", "\\", "*", "_", "~", "[", "]", "(", ")", "<", ">", "&", "#", "-", "|", "\u0085", "\u000b", "\ufeff", "é", "first\nsecond"}
	marks := []string{"strong", "emphasis", "strike_through", "link"}
	for i := range renderSampleGenerated {
		var nodes []*Node
		for range rng.IntN(12) + 1 {
			var text strings.Builder
			for range rng.IntN(10) + 1 {
				text.WriteString(pieces[rng.IntN(len(pieces))])
			}
			node := &Node{Type: "text", Text: text.String()}
			if rng.IntN(4) != 0 {
				node.Marks = append(node.Marks, Mark{Type: "inlineCode"})
			}
			for _, mark := range marks {
				if rng.IntN(4) != 0 {
					continue
				}
				if mark == "link" {
					node.Marks = append(node.Marks, Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com/a"), Title: Some("t")}}})
					continue
				}
				node.Marks = append(node.Marks, Mark{Type: mark})
			}
			nodes = append(nodes, node)
		}
		add(fmt.Sprintf("generated-%d", i), nodes...)
	}
	add("fence-four-at-line-start", renderSampleCode("```"), renderSampleCode("a"))
	add("padded-backtick-start", renderSampleCode("`a"), renderSampleCode("b", "strong"))
	add("padded-backtick-end", renderSampleCode("a", "strong"), renderSampleCode("b`"))
	add("run-crosses-nodes", renderSampleCode("a``"), renderSampleCode("``", "strong"), renderSampleCode("``b"))
	add("strong-outside-code", renderSampleCode("a", "strong"), renderSampleCode("``", "strong"), renderSampleCode("b"))
	add("code-outside-strong", renderSampleCode("a"), renderSampleCode("``", "strong"), renderSampleCode("b", "strong"))
	add("spaces-before-backtick", renderSampleCode("  "), renderSampleCode("`x"))
	for _, count := range []int{40, 500, 2000} {
		for _, lead := range []bool{false, true} {
			for _, ticks := range []bool{false, true} {
				tail := 700_000
				if count == 40 {
					tail = 200_000
				} else if ticks {
					tail = 20_000
				}
				samples = append(samples, renderSample{fmt.Sprintf("review-%d-leading-%v-backticks-%v", count, lead, ticks), codeSpanWorkTree(count, tail, ticks, lead)})
			}
		}
	}
	for _, fixture := range loadFixtures(t) {
		doc, err := FromJSON(fixture.PMJSON)
		if err != nil {
			t.Fatalf("fixture %s: %v", fixture.Name, err)
		}
		samples = append(samples, renderSample{"fixture-" + fixture.Name, doc})
	}
	paths, err := filepath.Glob("testdata/corpus/*.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		markdown, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := Parse(string(markdown))
		if err != nil {
			continue
		}
		samples = append(samples, renderSample{"corpus-" + filepath.Base(path), doc})
	}
	return samples
}
