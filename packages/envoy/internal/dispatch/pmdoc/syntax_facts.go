package pmdoc

import (
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// SyntaxNode is one node of the editor parser's syntax tree. From and To and every place in Data
// are UTF-8 byte offsets into the Markdown ReadSyntax read; a node with no position has -1 for
// From and To. Value, the node's own characters, is present on text, code, inlineCode, html and
// yaml nodes. A reader takes syntax from this tree, never from the document's drawing of it:
// display rules can replace a block with text and so erase what syntax it carried.
type SyntaxNode = mdengine.SyntaxNode

// ReadSyntax reads markdown as the editor parser reads it, with each node's place in byte
// offsets. It applies no typed-block schema, mints no id, builds no document and makes no schema
// refusal (SyntaxOnly): directive names and attributes remain the ones the author wrote, even
// where a document write would refuse them. It uses the same parser and remark plugins as every
// document read (engineRead). An adapter error is returned to the caller, never replaced with an
// empty tree.
func ReadSyntax(markdown string) (*SyntaxNode, error) {
	_, result, err := engineRead(markdown, mdengine.ReadPolicy{
		SoftBreaks:  mdengine.SoftBreaksSpace,
		RawHTML:     mdengine.RawHTMLRefuse,
		TypedBlocks: mdengine.TypedBlocksNone,
		SyntaxOnly:  true,
	}, true)
	if err != nil {
		return nil, err
	}
	if result.Syntax == nil {
		return nil, errors.New("pmdoc: the Markdown engine answered no syntax tree")
	}
	return result.Syntax, nil
}

// WalkSyntax visits node and its descendants in document order. A visit returning false skips
// that node's descendants, as Walk does for the document tree.
func WalkSyntax(node *SyntaxNode, visit func(*SyntaxNode) bool) {
	if node == nil || !visit(node) {
		return
	}
	for index := range node.Children {
		WalkSyntax(&node.Children[index], visit)
	}
}

// SyntaxText is the text a syntax node holds: its own Value or its children's in order, with a
// soft or a hard break read as one space. It reads syntax, not Markdown spelling, so a heading
// that quotes a word, a link's words or the alternate text of a picture is read as those words.
func SyntaxText(node *SyntaxNode) string {
	if node.Value != nil {
		return *node.Value
	}
	if node.Alt != nil {
		return *node.Alt
	}
	if node.Type == "break" {
		return " "
	}
	var text string
	for index := range node.Children {
		text += SyntaxText(&node.Children[index])
	}
	return text
}
