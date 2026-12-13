package pmdoc

import "github.com/sjawhar/envoy/internal/dispatch/mdengine"

// DecisionCard is where the browser reader draws a decision card in a body: Position is the place,
// counted from 1, of the top-level block that holds the first `ask` the reader draws a card for,
// and Type is that block's type, the Proof node the reader makes of it. The ask block's own type is
// that block's type only where the ask block stands at the top of the body. A card nowhere is the
// zero DecisionCard.
type DecisionCard struct {
	Position int
	Type     string
}

// FindDecisionCard answers where the browser reader draws the first decision card in markdown, and
// whether it draws one at all.
//
// It exists for a body the parse refuses. The reader draws a card for each container it opens of a
// type that waits on a person (TypeWaitsOnPerson), whatever else in the body the server's parse
// refuses and whatever opener the container has: a body refused for a link reference definition,
// an HTML comment, an unknown directive, a malformed table or a deep nesting draws its card in
// full - header, urgency pill and both option rows - and nobody can answer it where it stands. It
// reads the parser's syntax tree, before any schema step, so it finds the container the parser
// opened as the rule over a refused body reads it (itemblocks.Check).
//
// It is read-only. It reads markdown and names a place in it: it refuses nothing, mints no block
// id, stores nothing and touches no tree, budget or document of its caller's. A body this names is
// refused by its caller, never here. It reads the body as Parse does: a byte order mark the body
// starts with is dropped before its first line, as the reader drops it, so an `ask` opened behind
// one mark is found, and one behind two is not.
func FindDecisionCard(markdown string) (DecisionCard, bool) {
	policy := serverRead
	policy.TypedBlocks = mdengine.TypedBlocksNone
	policy.SyntaxOnly = true
	reading, err := readMarkdown(markdown, readOptions{policy: policy, frontmatter: true, at: fromStart, syntax: true})
	if err != nil || reading.syntax == nil {
		// A read that fails is this package's bug or a limit of the engine, never a shape of the
		// body: the body keeps the verdict its own parse gave it.
		return DecisionCard{}, false
	}
	position := 0
	for index := range reading.syntax.Children {
		block := &reading.syntax.Children[index]
		// A definition is no block of the document; front matter is one, as Parse holds it.
		if block.Type == "definition" {
			continue
		}
		position++
		if holdsWaitingBlock(block) {
			return DecisionCard{Position: position, Type: proofTypeOf(block)}, true
		}
	}
	return DecisionCard{}, false
}

// holdsWaitingBlock reports whether node is or holds a container the parser opened of a type that
// waits on a person, wherever it stands: in a quote, in a list item, in another typed block.
func holdsWaitingBlock(node *mdengine.SyntaxNode) bool {
	if node.Type == "containerDirective" && node.Name != nil && TypeWaitsOnPerson(*node.Name) {
		return true
	}
	for index := range node.Children {
		if holdsWaitingBlock(&node.Children[index]) {
			return true
		}
	}
	return false
}

// proofTypeOf is the Proof node type the reader makes of block, a top-level node of the syntax tree
// that holds a container: a typed block is its directive's name.
func proofTypeOf(block *mdengine.SyntaxNode) string {
	switch block.Type {
	case "containerDirective":
		return *block.Name
	case "list":
		if block.Ordered != nil && *block.Ordered {
			return "ordered_list"
		}
		return "bullet_list"
	case "footnoteDefinition":
		return "footnote_definition"
	}
	return block.Type
}
