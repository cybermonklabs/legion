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

type ContentRuns = mdengine.ContentRuns

// ReadSyntax reads markdown as the editor parser reads it, with each node's place in byte
// offsets. It applies no typed-block schema, mints no id, builds no document and makes no schema
// refusal (SyntaxOnly): directive names and attributes remain the ones the author wrote, even
// where a document write would refuse them. It uses the same parser and remark plugins as every
// document read (engineRead). An adapter error is returned to the caller, never replaced with an
// empty tree.
func ReadSyntax(markdown string) (*SyntaxNode, error) {
	return readSyntax(markdown, false)
}

// ReadInlineSyntax is ReadSyntax of one textblock's inline Markdown: no construct opens a block,
// so text whose first bytes would open a heading, fence or HTML block on their own reads as the
// inline text it is inside its line.
func ReadInlineSyntax(markdown string) (*SyntaxNode, error) {
	return readSyntax(markdown, true)
}

func readSyntax(markdown string, inline bool) (*SyntaxNode, error) {
	_, result, err := engineRead(markdown, mdengine.ReadPolicy{
		SoftBreaks:  mdengine.SoftBreaksSpace,
		RawHTML:     mdengine.RawHTMLRefuse,
		TypedBlocks: mdengine.TypedBlocksNone,
		SyntaxOnly:  true,
		Inline:      inline,
	}, true)
	if err != nil {
		return nil, err
	}
	if result.Syntax == nil {
		return nil, errors.New("pmdoc: the Markdown engine answered no syntax tree")
	}
	return result.Syntax, nil
}

// ParseRenderingWithSyntax parses markdown as ParseRendering does and answers, from the same read,
// the parser's syntax tree with each node's place in byte offsets, as ReadSyntax's, though read
// under the block schema that holds the document's typed blocks: a reader that needs both the
// document and where its syntax stands makes one engine call.
func ParseRenderingWithSyntax(markdown string) (*Node, *SyntaxNode, error) {
	reading, err := readRenderingWithSyntax(markdown)
	if err != nil {
		return nil, nil, err
	}
	ensureBlockIDs(reading.doc, mintBlockID)
	return reading.doc, reading.syntax, nil
}

// readRenderingWithSyntax is the read ParseRenderingWithSyntax makes, before any id is minted.
func readRenderingWithSyntax(markdown string) (engineReading, error) {
	reading, err := readMarkdown(markdown, readOptions{frontmatter: true, budget: readBackBudget(), at: fromStart, syntax: true})
	if err != nil {
		return engineReading{}, err
	}
	if reading.syntax == nil {
		return engineReading{}, errors.New("pmdoc: the Markdown engine answered no syntax tree")
	}
	return reading, nil
}

// EngineFailed reports whether err is the Markdown engine failing to answer, rather than its
// refusal of the Markdown it read: a build without cgo, a closed engine, a call past its CPU time
// or heap limit, or a throw of its script. A reader answers a refusal itself and returns a failure
// to its caller.
func EngineFailed(err error) bool {
	var thrown *mdengine.ScriptError
	return errors.Is(err, mdengine.ErrUnavailable) || errors.Is(err, mdengine.ErrClosed) ||
		errors.Is(err, mdengine.ErrCPULimit) || errors.Is(err, mdengine.ErrMemoryLimit) || errors.As(err, &thrown)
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
