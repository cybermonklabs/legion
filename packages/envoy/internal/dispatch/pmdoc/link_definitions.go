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

// linkReferenceDefinitions is goldmark's link reference definition transformer reading no more of a
// paragraph than its first maxReferenceLines lines. Goldmark takes each definition it parses out of
// the paragraph's lines by copying every line after it (parser/link_ref.go:41-50 at v1.8.6), so a
// paragraph of n definitions costs n² line copies: a mebibyte of `[a]: b` lines took a minute to
// refuse. Without the write parse option (Parse, ParseWithSourceStarts, ParseRendering), a
// definition is still refused (convertedBlocks); the display read keeps the bound and refuses
// nothing. Under the write parse option (inlineReferenceLinksKey), a paragraph longer than
// maxReferenceLines lines from whose first maxReferenceLines lines goldmark took a definition is
// recorded (longReferenceParagraphKey) and refused, because a definition or title crossing the cut
// would otherwise be read as literal text rather than as the browser editor reads it.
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
		// Every line it read was a definition, and goldmark took the paragraph out: the rest is a
		// paragraph of its own where that one stood.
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

// removeLinkReferenceDefinitions removes every LinkReferenceDefinition block from root's tree, and
// reports whether it removed one. Under the write parse option, goldmark has already resolved
// every reference use into a Link or Image node carrying the definition's destination and title;
// dropping the definition nodes before browserListSpacing, refuseBlocks, convert, sourceStarts and
// outlineOf leaves every downstream walk seeing one goldmark block per tree child.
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
