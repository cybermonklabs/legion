package pmdoc

import (
	"bytes"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	gmtext "github.com/yuin/goldmark/text"
)

const maxReferenceLines = 1_024

var (
	inlineReferenceLinksKey   = parser.NewContextKey()
	longReferenceParagraphKey = parser.NewContextKey()
)

type linkReferenceDefinitions struct{ parser.ParagraphTransformer }

func (t linkReferenceDefinitions) Transform(node *ast.Paragraph, reader gmtext.Reader, pc parser.Context) {
	lines := node.Lines()
	if lines.Len() <= maxReferenceLines {
		t.ParagraphTransformer.Transform(node, reader, pc)
		return
	}
	firstStart := lines.At(0).Start
	parent, next := node.Parent(), node.NextSibling()
	prev := node.PreviousSibling()
	rest := lines.Sliced(maxReferenceLines, lines.Len())
	head := gmtext.NewSegments()
	head.AppendAll(lines.Sliced(0, maxReferenceLines))
	node.SetLines(head)
	t.ParagraphTransformer.Transform(node, reader, pc)
	tookDefinition := node.Parent() == nil || node.PreviousSibling() != prev
	if tookDefinition && pc.Get(inlineReferenceLinksKey) != nil && pc.Get(longReferenceParagraphKey) == nil {
		pc.Set(longReferenceParagraphKey, firstStart)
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

func removeLinkReferenceDefinitions(root ast.Node) (removed bool) {
	for node := root.FirstChild(); node != nil; {
		next := node.NextSibling()
		switch node.Kind() {
		case ast.KindLinkReferenceDefinition:
			root.RemoveChild(root, node)
			removed = true
		case ast.KindBlockquote, ast.KindList, ast.KindListItem, kindTypedDirective, extensionast.KindFootnote:
			removed = removeLinkReferenceDefinitions(node) || removed
		}
		node = next
	}
	return removed
}

// ParseInlineReadingDefinitions is ParseInline of markdown less each link reference definition a
// write's parse takes out of it at the document's level, each use of one in the text left read
// as that parse reads it, a link to the definition's address and title. A replace's `with` that
// holds a block of HTML is written as inline text where it lands, where the HTML opens no block
// (docs' readReplacementWith), and a definition in it is read as every write reads one rather
// than as that text. The definitions are found by a parse of their own, which spends a budget of
// its own; a definition inside a list item or a quote is not looked for, and stays the text it
// is to ParseInline.
func ParseInlineReadingDefinitions(markdown string, budget *WriteBudget) ([]*Node, error) {
	source := []byte(LineFeeds(markdown))
	root, err := blockReader.parse(source, false, NewWriteBudget(), fromStart)
	if err != nil {
		return nil, err
	}
	context := parser.NewContext()
	rest := make([]byte, 0, len(source))
	from := 0
	for block := root.FirstChild(); block != nil; block = block.NextSibling() {
		definition, ok := block.(*ast.LinkReferenceDefinition)
		if !ok {
			continue
		}
		context.AddReference(parser.NewReference(definition.Label, definition.Destination, definition.Title))
		lines := definition.Lines()
		end, last := len(source), lines.At(lines.Len()-1).Stop
		if newline := bytes.IndexByte(source[last:], '\n'); newline >= 0 {
			end = last + newline + 1
		}
		rest = append(rest, source[from:lineStart(source, lines.At(0).Start)]...)
		from = end
	}
	nodes, err := readInline(string(append(rest, source[from:]...)), inlineMarkdown.run, context, budget)
	if err != nil {
		return nil, err
	}
	if err := refuseUncreatableFragment(nodes, nil); err != nil {
		return nil, err
	}
	return nodes, nil
}
