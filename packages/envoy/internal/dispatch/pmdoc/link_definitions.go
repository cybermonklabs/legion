package pmdoc

import (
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

// removeLinkReferenceDefinitions removes every LinkReferenceDefinition block from root's tree.
// Under the write parse option, goldmark has already resolved every reference use into a Link or
// Image node carrying the definition's destination and title; dropping the definition nodes before
// browserListSpacing, refuseBlocks, convert, sourceStarts and outlineOf leaves every downstream
// walk seeing one goldmark block per tree child.
func removeLinkReferenceDefinitions(root ast.Node) {
	for node := root.FirstChild(); node != nil; {
		next := node.NextSibling()
		switch node.Kind() {
		case ast.KindLinkReferenceDefinition:
			root.RemoveChild(root, node)
		case ast.KindBlockquote, ast.KindList, ast.KindListItem, kindTypedDirective, extensionast.KindFootnote:
			removeLinkReferenceDefinitions(node)
		}
		node = next
	}
}
