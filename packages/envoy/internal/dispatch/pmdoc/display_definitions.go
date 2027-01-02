package pmdoc

import (
	"maps"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/util"
)

const maxDrawnRounds = 8

type displayDefinitions struct {
	document parser.Context
	spelled  map[int]string
	notes    footnoteDefinitions
}

func readDisplayDefinitions(root ast.Node, source []byte, context parser.Context) displayDefinitions {
	read := displayDefinitions{notes: footnoteDefinitionsOf(context)}
	if len(context.References()) == 0 || context.Get(longReferenceParagraphKey) != nil || context.Get(misplacedLineKey) != nil {
		return read
	}
	uses := definitionUsesIn(root, source)
	if len(uses.definitions) == 0 {
		return read
	}
	read.document, read.spelled = context, map[int]string{}
	for definition := range uses.spelledInline() {
		read.spelled[definition.Pos()] = util.ToLinkReference(definition.Label)
	}
	return read
}

func (d displayDefinitions) usedWhereDrawn(body []byte, spans []textRange, mode DisplayMode) displayDefinitions {
	for range maxDrawnRounds {
		drawn := d.inDrawnBlocks(body, spans, mode)
		if len(drawn.spelled) == len(d.spelled) && len(drawn.notes.byLabel) == len(d.notes.byLabel) {
			return d
		}
		d = drawn
	}
	d.spelled, d.notes = nil, footnoteDefinitions{}
	return d
}

func (d displayDefinitions) inDrawnBlocks(body []byte, spans []textRange, mode DisplayMode) displayDefinitions {
	if len(d.spelled) == 0 && len(d.notes.byLabel) == 0 {
		return d
	}
	budget, used := NewWriteBudget(), &drawnLabels{labels: map[string]bool{}, notes: map[string]bool{}}
	for _, span := range spans {
		displaySpanNodes(body[span.start:span.stop], span.start, budget, d, mode, used)
	}
	spelled := map[int]string{}
	for position, label := range d.spelled {
		if used.labels[label] {
			spelled[position] = label
		}
	}
	d.spelled, d.notes = spelled, d.notes.among(used.notes)
	return d
}

type drawnLabels struct {
	unvisitedDisplay
	parsedLabels, labels, notes map[string]bool
}

func (l *drawnLabels) parsed(root ast.Node, source []byte, _ int) {
	l.parsedLabels = definitionUsesIn(root, source).labels
}

func (l *drawnLabels) drawn(root ast.Node, _ []byte, _ int) {
	maps.Copy(l.labels, l.parsedLabels)
	for node := root; node != nil; node = nextInTree(root, node) {
		if note, ok := node.(*extensionast.Footnote); ok {
			l.notes[string(note.Ref)] = true
		}
	}
}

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
	settleDefinitions(root, definitionUsesIn(root, source).definitions, source, spelled)
	settled.space(root, false, false)
	count := countedElements(context)
	count.weighAgain(root, source)
	return count.refusal(source, 1)
}
