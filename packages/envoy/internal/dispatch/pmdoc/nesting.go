package pmdoc

import (
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
)

// maxNesting is how many blocks a markdown document may open inside one another. Quotes, lists,
// list items, typed blocks, and footnote definitions each count one. The next block is refused
// before any deep tree is built. It is also the bound past which the browser editor's parser reads
// a list or a quote opener as the text it is (maxBlockNesting, proof-editor's block-nesting.ts),
// so a document this refuses is the one the browser draws as text.
const maxNesting = 100

// maxTypedNesting is how many typed blocks a markdown document may open inside one another, the
// bound past which the browser editor's parser reads a `:::` opener as the text it is
// (maxDirectiveNesting, proof-editor's directive-container.ts). Each typed block counts toward
// maxNesting as well.
const maxTypedNesting = 32

// maxInlineNesting is how many inline marks a textblock's markdown may open inside one another.
// Emphasis, strong, strikethrough, links, images and code spans each count one, as the parser nests
// them: a run of four `*` either side is two strong marks.
//
// The bound also refuses, at write, a body that would hold a reader's browser tab. The browser
// editor's parse (micromark) resolves what each emphasis or strong pair encloses again each time
// an enclosing pair closes, so its work on pairs nested one inside another grows with the square
// of their depth. Two readings, taken on 2026-11-21 in INFRA-3149's pod
// (cybermonklabs/legion#4445), hold the bound where it stands:
//
//   - At the bound, emphasis or strong nested 100 deep costs the browser's engines 422,392
//     `attention` steps, about 15 ms; 800 deep costs 26,899,192 and 4,000 deep 672,095,992,
//     about 55 s (cybermonklabs/legion#4437).
//   - The deepest emphasis or strong nesting of the proof editor's upgrade corpus is 2, and so is
//     its deepest inline nesting of any kind: 1,532 bodies (every docs/**/*.md,
//     packages/*/AGENTS.md, AGENTS.md and packages/proof-editor/**/*.md of the repository, and
//     twelve made-up shapes), which the browser's three engines read in both soft-break modes as
//     9,192 documents.
const maxInlineNesting = 100

// nestingError is markdown nested past a bound: a block nestingGuard refused, opened inside
// maxNesting blocks or, typed, a typed block opened inside maxTypedNesting typed blocks; or a
// textblock's inline marks past maxInlineNesting (inlineNesting). line counts from 0 in the source
// the parser read, and parseMarkdown moves it to count from 0 in what the caller wrote.
type nestingError struct {
	line   int
	inline bool
	typed  bool
}

func (e nestingError) Error() string {
	if e.inline {
		return fmt.Sprintf("%v: line %d starts text nested inside more than %d inline marks; a document nests at most %d inline marks (emphasis, strong, strikethrough, links, images and code)", ErrSchema, e.line+1, maxInlineNesting, maxInlineNesting)
	}
	if e.typed {
		return fmt.Sprintf("%v: line %d opens a typed block inside %d typed blocks; %s", ErrSchema, e.line+1, maxTypedNesting, typedBlockBound)
	}
	return fmt.Sprintf("%v: line %d opens a block inside %d blocks; %s", ErrSchema, e.line+1, maxNesting, blockBound)
}

func (nestingError) Unwrap() error { return ErrSchema }

var blockBound = fmt.Sprintf("a document nests at most %d blocks (quotes, lists and their items, typed blocks and footnote definitions)", maxNesting)

var typedBlockBound = fmt.Sprintf("a document nests at most %d typed blocks", maxTypedNesting)

// renderedNesting is err, the parser's refusal of the markdown doc renders to, with a refusal of
// blocks nested past maxNesting, or of typed blocks nested past maxTypedNesting, told instead by
// how many such blocks doc nests (treeNestingRefusal): the line such a refusal names counts lines
// of a rendering nobody wrote. A write whose own markdown nests within the bound can land deep
// enough in a document that the result nests past it.
func renderedNesting(doc *Node, err error) error {
	nesting := nestingError{}
	if !errors.As(err, &nesting) || nesting.inline {
		return err
	}
	if refusal := treeNestingRefusal(doc, nesting.typed); refusal != nil {
		return refusal
	}
	return err
}

// treeNestingRefusal is the refusal of doc's markdown for nesting more blocks than maxNesting, or
// with typed more typed blocks than maxTypedNesting, told by how many doc nests; nil where doc
// nests within that bound. renderedNesting and RenderBuiltTree both refuse with it.
func treeNestingRefusal(doc *Node, typed bool) error {
	bound, nested, rule := maxNesting, "blocks", blockBound
	if typed {
		bound, nested, rule = maxTypedNesting, "typed blocks", typedBlockBound
	}
	if nesting := blockNesting(doc, typed); nesting > bound {
		return fmt.Errorf("%w: the result nests %d %s inside one another; %s", ErrSchema, nesting, nested, rule)
	}
	return nil
}

// blockNesting is how many blocks node's markdown nests one inside another to write its deepest
// block, counted as maxNesting counts them: a quote, a list, a list item, a typed block and a
// footnote definition each count one; with typedOnly, only typed blocks count, as maxTypedNesting
// counts them. It recurses once per level of node, as rendering does, and renderedNesting calls it
// only on a tree that rendered, which Validate holds within MaxTreeDepth.
func blockNesting(node *Node, typedOnly bool) int {
	deepest := 0
	for _, child := range node.Children {
		deepest = max(deepest, blockNesting(child, typedOnly))
	}
	switch node.Type {
	case "blockquote", "bullet_list", "ordered_list", "list_item", "footnote_definition":
		if !typedOnly {
			deepest++
		}
	default:
		if IsTypedBlock(node.Type) {
			deepest++
		}
	}
	return deepest
}

// MaxTreeDepth is how many levels below the document a node may stand: the document is level 0 and
// each node one level below its parent. It bounds the recursive walks over browser-authored CRDT
// trees as well as schema validation and parsing, and it sits where every reader of a valid tree
// serves it with room to spare. The tightest is the document token (Node.TokenJSON): encoding/json
// refuses a value nested past 10,000 arrays and objects (from Go 1.27 it will not marshal one, and
// no version decodes one), and a node at level d is nested 2d+1 deep, an object and a content
// array per level, its marks and their attributes three deeper, and a mark attribute's value at
// most maxMarkAttrNesting more: 2,103 at this bound (a node's own attributes stand two levels
// shallower and their values one deeper). The next is GET /blocks, which hashes each block's
// subtree apart from the others, so its work grows with the square of the depth. Markdown, at most
// maxNesting blocks deep, makes trees about a tenth as deep.
const MaxTreeDepth = 1_000

func treeDepthError(depth int) error {
	if depth <= MaxTreeDepth {
		return nil
	}
	return fmt.Errorf("%w: a node %d levels deep; a document nests at most %d levels", ErrSchema, depth, MaxTreeDepth)
}

// ygoValueNesting is how many arrays and objects ygo lets one value it stores nest inside one
// another. From v1.51.1 its YText.Insert, Format and ApplyDelta panic on a value nested deeper
// (crdt.maxTextValueDepth), and its decoder refuses one in an update's lib0 values
// (encoding.maxAnyDepth), as it reads an element's attributes.
const ygoValueNesting = 100

// maxNodeAttrNesting is how many arrays and objects a node's attribute value may nest inside one
// another: ygo stores an element attribute's value as it is. The schema's own attributes are
// scalars or lists of them.
const maxNodeAttrNesting = ygoValueNesting

// maxMarkAttrNesting is how many arrays and objects a mark's attribute value may nest inside one
// another: ygo stores a mark as one value, the map of its attributes, so each attribute's value
// nests one level less than ygo allows that map. ygo decodes a mark a client sends from JSON, as
// deep as encoding/json reads, so without this bound a mark alone could take the document token
// past what it encodes, and writing it back through ygo would panic.
const maxMarkAttrNesting = ygoValueNesting - 1

func attrNestingError(kind, typ string, limit int, block BlockValues, carried carriedAttrs) error {
	// Core fields cannot exceed either nesting limit. Report the first offending name
	// in lexical order, without sorting attributes on the successful path.
	var first string
	found := false
	for _, attrs := range [...]map[string]any{block, carried} {
		for name, value := range attrs {
			if (!found || name < first) && nestsPast(value, limit) {
				first, found = name, true
			}
		}
	}
	if found {
		return fmt.Errorf("%w: %s %q attribute %q nests more than %d arrays and objects", ErrSchema, kind, typ, first, limit)
	}
	return nil
}

func nestsPast(value any, limit int) bool {
	past := func(items iter.Seq[any]) bool {
		if limit < 1 {
			return true
		}
		for item := range items {
			if nestsPast(item, limit-1) {
				return true
			}
		}
		return false
	}
	switch v := value.(type) {
	case []any:
		return past(slices.Values(v))
	case map[string]any:
		return past(maps.Values(v))
	case BlockValues:
		return past(maps.Values(v))
	case []string, []float64:
		return limit < 1
	}
	return false
}
