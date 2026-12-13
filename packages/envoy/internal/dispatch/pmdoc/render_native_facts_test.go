package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

type nativeCodeFact struct {
	open, width, close int
}

type recordingCodeParser struct {
	parser.InlineParser
	facts *[]nativeCodeFact
}

func (p recordingCodeParser) Parse(parent ast.Node, block gmtext.Reader, pc parser.Context) ast.Node {
	line, start := block.PeekLine()
	width := 0
	for width < len(line) && line[width] == '`' {
		width++
	}
	node := p.InlineParser.Parse(parent, block, pc)
	fact := nativeCodeFact{open: start.Start, width: width, close: -1}
	if _, paired := node.(*ast.CodeSpan); paired {
		_, end := block.Position()
		fact.close = end.Start - width
	}
	*p.facts = append(*p.facts, fact)
	return node
}

// The recorder delegates every decision to the existing parser. It runs immediately before the
// default code-span parser, which always answers either a span or a literal text node, so the
// default parser is never reached twice. Other constructs and escapes remain the pipeline's.
func nativeFactReader(rules delimiterRules, facts *[]nativeCodeFact) inlineReader {
	options := inlineParserOptions(rules)
	options = append(options, parser.WithInlineParsers(util.Prioritized(recordingCodeParser{
		InlineParser: parser.NewCodeSpanParser(), facts: facts,
	}, 99)))
	return inlineReader{
		run:             parser.NewParser(options...),
		withDefinitions: parser.NewParser(append(options, footnoteParserOptions()...)...),
	}
}

func TestNativeCodeFactsPreserveTheReadersAndShowChangedPartners(t *testing.T) {
	five := strings.Repeat("`", 5)
	prefix := "![a```b](x)**"
	crossPrefix := "![a`````b](x)**"
	adjacent := "![a```b](x)\\`"
	cases := []struct {
		name, source string
		first        nativeCodeFact
	}{
		{"full-first-counterexample", prefix + five + "p``q" + five + "**" + five + " ````x " + five,
			nativeCodeFact{3, 3, -1}},
		{"compact-first-counterexample", prefix + "```p``q```**" + five + " ````x " + five,
			nativeCodeFact{3, 3, len(prefix)}},
		{"full-cross-node", crossPrefix + five + " `` " + five + "**``` `` ```",
			nativeCodeFact{3, 5, len(crossPrefix)}},
		{"compact-cross-node", crossPrefix + "``` `` ```**``` `` ```",
			nativeCodeFact{3, 5, -1}},
		{"full-escaped-adjacency", adjacent + five + "p`q" + five + "**" + five + " ````x " + five + "**",
			nativeCodeFact{3, 3, -1}},
		{"compact-escaped-adjacency", adjacent + "``p`q``**" + five + " ````x " + five + "**",
			nativeCodeFact{3, 3, len(adjacent) - 1}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			for _, rules := range []delimiterRules{editorRules, storedRules, flankingRules} {
				var facts []nativeCodeFact
				observed, diverged, err := parseInlineWithDefinitions(test.source, nil, nativeFactReader(rules, &facts))
				original, oldDiverged, oldErr := parseInlineWithDefinitions(test.source, nil, newInlineReader(rules))
				if fmt.Sprint(err) != fmt.Sprint(oldErr) || diverged != oldDiverged || !slices.Equal(inlineSignature(observed), inlineSignature(original)) {
					t.Errorf("rules %d: recording changes the read: %v / %v; divergence %t / %t", rules, err, oldErr, diverged, oldDiverged)
				}
				if len(facts) == 0 || facts[0] != test.first {
					t.Errorf("rules %d facts %v, want first %+v", rules, facts, test.first)
				}
				t.Logf("rules %d: source %q, native opener facts %v", rules, test.source, facts)
			}
		})
	}
}
