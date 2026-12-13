//go:build goldmarklinksources

package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
)

// These tests need goldmark v1.8.6 with patches/goldmark-link-value-sources.patch applied, which
// reports the segments each link's destination and title were materialized from.

// logicalValue is segment's value in the full writing that compact stands for: the padding the
// native segment holds, then its bytes with each recorded run at its true length.
func (t *compactRuns) logicalValue(compact []byte, segment gmtext.Segment) []byte {
	value := bytes.Repeat([]byte(" "), segment.Padding)
	at := segment.Start
	if t != nil {
		for _, run := range t.runs {
			if run.at < segment.Start || run.at >= segment.Stop {
				continue
			}
			value = append(value, compact[at:run.at]...)
			value = append(value, bytes.Repeat([]byte("`"), run.length)...)
			at = run.at + 3
		}
	}
	value = append(value, compact[at:segment.Stop]...)
	if segment.ForceNewline && len(value) != 0 && value[len(value)-1] != '\n' {
		value = append(value, '\n')
	}
	return value
}

func (t *compactRuns) logicalSources(compact []byte, sources parser.LinkValueSources) (destination, title []byte) {
	if sources.HasDestination {
		destination = t.logicalValue(compact, sources.Destination)
	}
	if sources.Title != nil {
		for index := range sources.Title.Len() {
			title = append(title, t.logicalValue(compact, sources.Title.At(index))...)
		}
	}
	return destination, title
}

// parseWithLinkSources parses source and gives each Link's and Image's Destination and Title the
// logical values its native sources materialize to, reporting how many it rebuilt and how many
// came from a reference.
func parseWithLinkSources(t *testing.T, reader parser.Parser, source []byte, table *compactRuns, counts map[string]int) ast.Node {
	t.Helper()
	context := parser.NewContext()
	context.Set(compactRunsKey, table)
	recorded := map[ast.Node]parser.LinkValueSources{}
	context.Set(parser.LinkValueSourcesKey, parser.LinkValueSourceObserver(func(node ast.Node, sources parser.LinkValueSources) {
		recorded[node] = sources
	}))
	root, err := parseSource(reader, source, context)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		sources, ok := recorded[node]
		if !ok {
			return ast.WalkContinue, nil
		}
		if sources.Reference {
			counts["reference_values"]++
			return ast.WalkContinue, nil
		}
		destination, title := table.logicalSources(source, sources)
		switch link := node.(type) {
		case *ast.Link:
			link.Destination, link.Title = destination, title
		case *ast.Image:
			link.Destination, link.Title = destination, title
		}
		counts["rebuilt_values"]++
		return ast.WalkContinue, nil
	})
	return root
}

// The native sources materialize every link and image value exactly as the parser did: on the
// full writings themselves, the rebuilt values equal the native ones; on the compact writings,
// they equal the full writing's native values, so the compact tree is the full tree.
func TestCompactRunsLinkValuesMatchTheFullWriting(t *testing.T) {
	counts := map[string]int{}
	for _, sample := range renderSamples(t) {
		encoded, err := sample.doc.JSON()
		if err != nil {
			t.Fatal(err)
		}
		doc, err := FromJSON(encoded)
		if err != nil {
			continue
		}
		doc = asWritten(doc)
		labels := definedFootnoteLabels(doc)
		for _, block := range doc.Children {
			if block.Type != "paragraph" || len(block.Children) == 0 {
				continue
			}
			for _, writing := range oracleWritings(block.Children, labels) {
				counts["writings"]++
				for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
					native := nativeParse(t, rules, writing.written)
					rebuilt := parseWithLinkSources(t, newInlineReader(rules).run, writing.written, nil, counts)
					if difference := sameTree(native, rebuilt, nil, writing.written, writing.written); difference != "" {
						counts["native_recipe_differences"]++
						t.Errorf("%s rules %d: the native sources do not rebuild the native values: %s; writing %.400q", sample.name, rules, difference, writing.written)
					}
				}
				fences, located := oracleSpans(block.Children, writing.spelling, writing.written)
				if !located {
					counts["unlocated"]++
					continue
				}
				compact, table := compactWriting(writing.written, fences)
				if len(table.runs) == 0 {
					continue
				}
				counts["compressed_writings"]++
				for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
					native := nativeParse(t, rules, writing.written)
					rebuilt := parseWithLinkSources(t, compactRunReader(rules), compact, table, counts)
					if difference := sameTree(native, rebuilt, table, writing.written, compact); difference != "" {
						counts["tree_differences"]++
						t.Errorf("%s rules %d: %s; writing %.700q; compact %.700q; runs %v", sample.name, rules, difference, writing.written, compact, table.runs)
					}
				}
			}
		}
	}
	recorded, _ := json.Marshal(counts)
	fmt.Println("COMPACT_LINK_COUNTS=" + string(recorded))
}
