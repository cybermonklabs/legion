package text

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/text/plain"
)

// Syntax is what this package reads of a body's syntax: its code contexts and its links, each at
// its place in the body, as the editor's own parser reads the body (ReadSyntax). Every reader here
// of a body's Markdown grammar takes its facts from one Syntax of that body, and so does a caller
// that reads them again (mentions.HeadRefs), so the body is parsed once.
type Syntax struct {
	// Code is every code context of the body, in order and never overlapping.
	Code []CodeRange
	// Links is every inline link and picture of the body, and every link to a reference
	// definition, in the order they open.
	Links []LinkRange
}

// LinkRange is one link or picture a body writes with brackets: Open is its first byte (the `[`,
// or a picture's `!`), Words the `]` its words end at, and Close the offset past its last byte
// (the `)` that ends its address, or the `]` that ends a reference link's label). Address is the
// place [start, end) of the address its resource writes, its angle brackets left out, or -1 for
// both where it writes none: a link to a reference definition. An autolink and a URL the parser
// links on its own have no brackets and are none.
type LinkRange struct {
	Open, Words, Close int
	Address            [2]int
}

// syntaxPolicy is how this package reads a body's syntax: the parser's own reading, with no
// typed-block step, so no block schema refuses a body or redraws a block of it, and no document
// built (SyntaxOnly), so a directive no schema of this engine declares still reads.
var syntaxPolicy = mdengine.ReadPolicy{
	SoftBreaks:  mdengine.SoftBreaksSpace,
	RawHTML:     mdengine.RawHTMLRefuse,
	TypedBlocks: mdengine.TypedBlocksNone,
	SyntaxOnly:  true,
}

// documentPolicy is how this package reads a piece of Markdown into the editor's document
// (ReadDocument): syntaxPolicy, with the document built.
var documentPolicy = mdengine.ReadPolicy{
	SoftBreaks:  mdengine.SoftBreaksSpace,
	RawHTML:     mdengine.RawHTMLRefuse,
	TypedBlocks: mdengine.TypedBlocksNone,
}

// syntaxSchema is the block schema this package builds the process's engine with where no block
// schema is installed on it yet (mdengine.Engine.InstallIfNone). A read with no typed-block step
// reads nothing of a schema, but the engine builds its assemblies from one, and a schema declares
// at least one type. Where pmdoc installed its manifest first, that one stands, and pmdoc's own
// install replaces this one.
const syntaxSchema = `{"version":1,"types":[{"name":"block","content":"block+","render":"host","attributes":{}}]}`

// testEngine is the engine UseEngineForTest put in place of the process's, or nil.
var testEngine atomic.Pointer[mdengine.Engine]

// syntaxEngine is the engine this package reads by: a test's (UseEngineForTest), else the
// process's one engine (mdengine.Shared), built with a block schema.
func syntaxEngine() (*mdengine.Engine, error) {
	if engine := testEngine.Load(); engine != nil {
		return engine, nil
	}
	engine, err := mdengine.Shared()
	if err != nil {
		return nil, fmt.Errorf("text: start the Markdown engine: %w", err)
	}
	if err := engine.InstallIfNone([]byte(syntaxSchema)); err != nil {
		return nil, fmt.Errorf("text: build the Markdown engine: %w", err)
	}
	return engine, nil
}

// UseEngineForTest makes engine the one this package reads every body's syntax by, until restore
// is called. A test gives it an engine that fails, such as one it has closed, to drive the
// engine's error through a reader to the caller that answers it. It changes what every reader of
// the process reads by, so the test that calls it runs alone.
func UseEngineForTest(engine *mdengine.Engine) (restore func()) {
	previous := testEngine.Swap(engine)
	return func() { testEngine.Store(previous) }
}

// SyntaxTree is the parser's syntax tree of body, with each node's place in byte offsets, under
// this package's reading (syntaxPolicy).
func SyntaxTree(body string) (*mdengine.SyntaxNode, error) {
	engine, err := syntaxEngine()
	if err != nil {
		return nil, err
	}
	result, err := engine.Read(context.Background(), body, syntaxPolicy, true)
	if err != nil {
		return nil, fmt.Errorf("text: read the syntax of a body: %w", err)
	}
	if result.Syntax == nil {
		return nil, errors.New("text: the Markdown engine answered no syntax tree")
	}
	return result.Syntax, nil
}

// ReadDocument reads markdown into the editor's document, as its ProseMirror JSON, under this
// package's reading (documentPolicy), minting no block id. A reader below the document schema's
// package that changes a piece of Markdown builds the piece's tree from this, and writes it back
// with WriteDocument.
func ReadDocument(markdown string) (json.RawMessage, error) {
	engine, err := syntaxEngine()
	if err != nil {
		return nil, err
	}
	result, err := engine.Read(context.Background(), markdown, documentPolicy, false)
	if err != nil {
		return nil, fmt.Errorf("text: read a body: %w", err)
	}
	return result.Doc, nil
}

// WriteDocument writes doc, a document's ProseMirror JSON, as Markdown with the editor's one
// writer.
func WriteDocument(doc json.RawMessage) (string, error) {
	return WriteDocumentWithCodeFence(doc, 0)
}

// WriteDocumentWithCodeFence preserves a caller's source fence when it can still enclose its value.
func WriteDocumentWithCodeFence(doc json.RawMessage, width int) (string, error) {
	engine, err := syntaxEngine()
	if err != nil {
		return "", err
	}
	result, err := engine.WriteWithCodeFence(context.Background(), doc, width)
	if err != nil {
		return "", fmt.Errorf("text: write a body: %w", err)
	}
	return result.Markdown, nil
}

// ReadSyntax reads body's code contexts and links from the parser's syntax tree (SyntaxTree).
//
// A code block, fenced or indented, runs over whole lines: from the start of the line its first
// byte stands on, containers' markers included, to past the line ending of its last line, since
// nothing of those lines is anything but the block's or its containers'. A code span runs from
// its opening backticks through its closing ones, as the parser places it. body is read as a
// whole text from its start: the byte order mark it may start with is dropped before its first
// line is read (plain.WithoutLeadingMark), as the browser's reader drops it, so a block opened on
// the line behind the mark starts past the mark, which is no code.
func ReadSyntax(body string) (Syntax, error) {
	tree, err := SyntaxTree(body)
	if err != nil {
		return Syntax{}, err
	}
	return SyntaxOf(body, tree)
}

// SyntaxOf is what ReadSyntax reads of body's syntax tree, tree being a tree of exactly body. A
// code span with no place of its backticks is an engine that records no facts of the syntax,
// which is an error.
func SyntaxOf(body string, tree *mdengine.SyntaxNode) (Syntax, error) {
	var syntax Syntax
	var missing error
	var walk func(node *mdengine.SyntaxNode)
	walk = func(node *mdengine.SyntaxNode) {
		if node.From >= 0 && node.To >= node.From && node.To <= len(body) {
			switch node.Type {
			case "code":
				start := lineStartOf(body, node.From)
				syntax.Code = append(syntax.Code, CodeRange{Start: start, End: lineEndOf(body, node.To), Block: true, Opener: start})
				return
			case "inlineCode":
				if node.Data == nil || node.Data.CodeSpan == nil {
					missing = fmt.Errorf("text: the Markdown engine placed no backticks of the code span at byte %d", node.From)
					return
				}
				syntax.Code = append(syntax.Code, CodeRange{Start: node.From, End: node.To, Opener: node.Data.CodeSpan.OpenerEnd})
				return
			case "link", "image", "linkReference":
				if link, ok := linkRangeOf(body, node); ok {
					syntax.Links = append(syntax.Links, link)
				}
			}
		}
		for index := range node.Children {
			walk(&node.Children[index])
		}
	}
	walk(tree)
	if missing != nil {
		return Syntax{}, missing
	}
	slices.SortFunc(syntax.Code, func(left, right CodeRange) int { return left.Start - right.Start })
	slices.SortFunc(syntax.Links, func(left, right LinkRange) int { return left.Open - right.Open })
	return syntax, nil
}

// linkRangeOf is the range of a link or picture node the parser placed in body, and false for one
// written without brackets: an autolink (`<…>`) or a URL the parser links on its own, whose first
// byte is no `[` or `!`. The `]` its words end at is the one the parser recorded where the link or
// picture writes its address (mdengine.ResourceFacts); a link to a reference definition, which the
// parser reads as a linkReference, records none, and its words, its children, end right before
// its label's `]`. A picture read from a reference definition holds its words as its alt text,
// with no child to place them, so it is none either.
func linkRangeOf(body string, node *mdengine.SyntaxNode) (LinkRange, bool) {
	link := LinkRange{Open: node.From, Close: node.To, Address: [2]int{-1, -1}}
	if node.Data != nil && node.Data.Resource != nil {
		resource := node.Data.Resource
		link.Words = resource.LabelEnd
		link.Address = [2]int{resource.Destination.Start, resource.Destination.End}
	} else if node.Type == "link" || node.Type == "linkReference" {
		link.Words = node.From + 1
		if count := len(node.Children); count > 0 && node.Children[count-1].To > link.Words {
			link.Words = node.Children[count-1].To
		}
	} else {
		return LinkRange{}, false
	}
	if node.From >= len(body) || body[node.From] != '[' && body[node.From] != '!' ||
		link.Words <= link.Open || link.Words >= link.Close || body[link.Words] != ']' {
		return LinkRange{}, false
	}
	return link, true
}

// AddressEnd is where the address of the link or picture whose address starts at start ends, the
// one the parser read between the `(` and the `)` of its resource, its angle brackets left out:
// a reference written there ends with the address, never with a word written after the link's
// `)`. It is false where no link's address starts at start.
func (s Syntax) AddressEnd(start int) (int, bool) {
	for _, link := range s.Links {
		if link.Address[0] == start {
			return link.Address[1], true
		}
	}
	return 0, false
}

// lineStartOf is the start of the line offset stands on: past the last line ending before it, or,
// on the first line, past the byte order mark body may start with, which the parse dropped.
func lineStartOf(body string, offset int) int {
	for at := offset; at > 0; at-- {
		if body[at-1] == '\n' || body[at-1] == '\r' {
			return at
		}
	}
	_, mark := plain.WithoutLeadingMark(body)
	return min(mark, offset)
}

// lineEndOf is past the line ending of the line offset ends, where one follows it at once, and
// offset itself where none does: a CR LF is one line ending.
func lineEndOf(body string, offset int) int {
	switch {
	case offset < len(body) && body[offset] == '\n':
		return offset + 1
	case offset < len(body) && body[offset] == '\r':
		if offset+1 < len(body) && body[offset+1] == '\n' {
			return offset + 2
		}
		return offset + 1
	}
	return offset
}
