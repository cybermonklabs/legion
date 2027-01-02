package pmdoc

import (
	"maps"

	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/util"
)

const maxDrawnRounds = 8

type displayDefinitions struct {
	document parser.Context
	spelled  map[int]string
}

func readDisplayDefinitions(root ast.Node, source []byte, context parser.Context) displayDefinitions {
	if len(context.References()) == 0 || context.Get(longReferenceParagraphKey) != nil || context.Get(misplacedLineKey) != nil {
		return displayDefinitions{}
	}
	uses := definitionUsesIn(root, source)
	if len(uses.definitions) == 0 {
		return displayDefinitions{}
	}
	read := displayDefinitions{document: context, spelled: map[int]string{}}
	for definition := range uses.spelledInline() {
		read.spelled[definition.Pos()] = util.ToLinkReference(definition.Label)
	}
	return read
}

func (d displayDefinitions) usedWhereDrawn(body []byte, spans []textRange, mode DisplayMode) displayDefinitions {
	for range maxDrawnRounds {
		drawn := d.spelledByDrawn(body, spans, mode)
		if len(drawn) == len(d.spelled) {
			return d
		}
		d.spelled = drawn
	}
	d.spelled = nil
	return d
}

func (d displayDefinitions) spelledByDrawn(body []byte, spans []textRange, mode DisplayMode) map[int]string {
	if len(d.spelled) == 0 {
		return d.spelled
	}
	budget, used := NewWriteBudget(), &drawnLabels{labels: map[string]bool{}}
	for _, span := range spans {
		displaySpanNodes(body[span.start:span.stop], span.start, budget, d, mode, used)
	}
	spelled := map[int]string{}
	for position, label := range d.spelled {
		if used.labels[label] {
			spelled[position] = label
		}
	}
	return spelled
}

type drawnLabels struct {
	unvisitedDisplay
	parsedLabels, labels map[string]bool
}

func (l *drawnLabels) parsed(root ast.Node, source []byte, _ int) {
	l.parsedLabels = definitionUsesIn(root, source).labels
}

func (l *drawnLabels) drawn(ast.Node, []byte, int) { maps.Copy(l.labels, l.parsedLabels) }

type documentReferences struct {
	parser.Context
	document parser.Context
}

func (c documentReferences) Reference(label string) (parser.Reference, bool) {
	if reference, ok := c.document.Reference(label); ok {
		return reference, true
	}
	return c.Context.Reference(label)
}

func (d displayDefinitions) settle(root ast.Node, source []byte, lines sourceLines, offset int, context parser.Context) error {
	if d.document == nil {
		return nil
	}
	spelled := func(definition *ast.LinkReferenceDefinition) bool {
		_, used := d.spelled[offset+definition.Pos()]
		return used
	}
	settled := readSettledItems(root, lines, spelled)
	settleDefinitions(definitionUsesIn(root, source).definitions, source, spelled)
	settled.space(root, false, false)
	count := countedElements(context)
	count.weighAgain(root, source)
	return count.refusal(source, 1)
}
