package pmdoc

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

const (
	maxReferenceLines = 1_024
	maxReferenceLabel = 999
)

var longReferenceParagraphKey = parser.NewContextKey()

type linkReferenceDefinitions struct{ parser.ParagraphTransformer }

func (t linkReferenceDefinitions) Transform(node *ast.Paragraph, reader gmtext.Reader, pc parser.Context) {
	lines := node.Lines()
	if lines.Len() <= maxReferenceLines {
		t.ParagraphTransformer.Transform(node, reader, pc)
		return
	}
	start := lines.At(0).Start
	parent, previous, next := node.Parent(), node.PreviousSibling(), node.NextSibling()
	rest := lines.Sliced(maxReferenceLines, lines.Len())
	head := gmtext.NewSegments()
	head.AppendAll(lines.Sliced(0, maxReferenceLines))
	node.SetLines(head)
	t.ParagraphTransformer.Transform(node, reader, pc)
	took := node.Parent() == nil || node.PreviousSibling() != previous
	if took && pc.Get(longReferenceParagraphKey) == nil {
		pc.Set(longReferenceParagraphKey, start)
	}
	if node.Parent() == nil {
		node = ast.NewParagraph()
		node.SetLines(gmtext.NewSegments())
		if next != nil {
			parent.InsertBefore(parent, next, node)
		} else {
			parent.AppendChild(parent, node)
		}
	}
	kept := node.Lines()
	kept.AppendAll(rest)
	node.SetLines(kept)
}

func refusedBeforeDefinitions(root ast.Node, source []byte, firstLine int) bool {
	htmlFlow := htmlFlowLines(root)
	for node := root; node != nil; node = nextInTree(root, node) {
		if _, definition := node.(*ast.LinkReferenceDefinition); definition {
			return false
		}
		if blockRefusal(node, source, firstLine, htmlFlow) != nil {
			return true
		}
	}
	return false
}

func takeLinkDefinitions(root ast.Node, source []byte, pc parser.Context, budget *WriteBudget, at origin) (took bool, err error) {
	if len(pc.References()) == 0 || refusedBeforeDefinitions(root, source, at.line) {
		return false, nil
	}
	lineOf := func(offset int) int {
		return at.line + bytes.Count(source[:min(offset, len(source))], []byte("\n"))
	}
	if start, long := pc.Get(longReferenceParagraphKey).(int); long {
		return true, fmt.Errorf("%w: line %d opens a paragraph of more than %d lines holding link reference definitions; put a blank line between definitions and the prose after them, or write the links inline",
			ErrSchema, lineOf(start), maxReferenceLines)
	}
	var definitions []*ast.LinkReferenceDefinition
	var broken referenceUse
	for node := root; node != nil; node = nextInTree(root, node) {
		if definition, ok := node.(*ast.LinkReferenceDefinition); ok {
			if len(definition.Label) <= maxReferenceLabel {
				definitions = append(definitions, definition)
			}
			continue
		}
		use, ok := referenceUseOf(node)
		if !ok {
			continue
		}
		if broken.node == nil && use.breaksItsLine() {
			broken = use
		}
		budget.elements.inlinedBytes += len(use.destination) + len(use.title)
		if budget.elements.inlinedBytes > MaxDocumentBytes {
			return true, fmt.Errorf("%w: spelling this write's reference-style links inline adds more than %d bytes, passing that at line %d; shorten the destinations or titles, or split the document",
				ErrTooManyElements, MaxDocumentBytes, lineOf(nodeOffset(node)))
		}
	}
	for _, definition := range definitions {
		if broken.node != nil && util.ToLinkReference(definition.Label) == util.ToLinkReference(broken.label) {
			return true, fmt.Errorf("%w: line %d defines a link whose title holds a line break, and line %d uses it in a heading or a table cell, which is written on one line; write the title on one line",
				ErrSchema, lineOf(definition.Pos()), lineOf(nodeOffset(broken.node)))
		}
		definition.Parent().RemoveChild(definition.Parent(), definition)
	}
	if !root.HasChildren() {
		return true, fmt.Errorf("%w: the markdown holds link reference definitions and no text, and a definition is stored only as the address of each link that names it; write it in the same markdown as those links",
			ErrSchema)
	}
	return true, nil
}

type referenceUse struct {
	node                      ast.Node
	destination, title, label []byte
}

func referenceUseOf(node ast.Node) (referenceUse, bool) {
	switch link := node.(type) {
	case *ast.Link:
		if link.Reference != nil {
			return referenceUse{node, link.Destination, link.Title, link.Reference.Value}, true
		}
	case *ast.Image:
		if link.Reference != nil {
			return referenceUse{node, link.Destination, link.Title, link.Reference.Value}, true
		}
	}
	return referenceUse{}, false
}

func (use referenceUse) breaksItsLine() bool {
	_, heading := ancestor[*ast.Heading](use.node)
	_, cell := ancestor[*extensionast.TableCell](use.node)
	return (heading || cell) && strings.Contains(titleOrNil(use.title).Value(), "\n")
}
