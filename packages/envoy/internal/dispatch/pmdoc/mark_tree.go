package pmdoc

import (
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// A write that anchors a quote marks the live document and then needs the tree that document
// reads as. MarkTreeRange gives it from
// the tree the write already holds, so the write reads the document once.

// MarkTreeRange is doc with mark written over the text the range r covers: the tree the document
// doc was read from reads back as after MarkRange writes that mark over r (find.go), block ids
// included. A text run r covers in part is split at the range's ends, the covered part carries the
// mark, and two runs left under equal marks are one run, as a read of the formatted Yjs text joins
// them.
//
// It copies the path to each text run it marks and shares every node off it with doc, as an
// operation on a document does (pathCopy): doc is left as it was, and the tree it answers holds
// the nodes it did not change.
//
// Its refusals are MarkRange's, for the same inputs: a range of no width or no document, a mark
// the schema does not hold, attributes nesting past the limit, a mark the textblock does not allow
// (MarkNotAllowedError, naming the first run in the range that refuses it) and ErrTargetNotFound
// where the range covers no text run. It validates nothing else, as MarkRange validates nothing:
// marking a document's text leaves every node's type, attributes and structure as they were.
func MarkTreeRange(doc *Node, r Range, mark Mark) (*Node, error) {
	return CurrentSchemaContext().MarkTreeRange(doc, r, mark)
}

// MarkTreeRange is the package function MarkTreeRange under this context.
func (c SchemaContext) MarkTreeRange(doc *Node, r Range, mark Mark) (*Node, error) {
	if doc == nil || r.From >= r.To {
		return nil, fmt.Errorf("%w: invalid mark range", ErrSchema)
	}
	if !c.manifest.marks[mark.Type] {
		return nil, fmt.Errorf("%w: mark %q", ErrSchema, mark.Type)
	}
	if err := attrNestingError("mark", mark.Type, maxMarkAttrNesting, nil, mark.Attrs.carried); err != nil {
		return nil, err
	}
	if err := standInMarked(doc, r); err != nil {
		return nil, err
	}
	spans := markedTextSpans(doc, r)
	if len(spans) == 0 {
		return nil, ErrTargetNotFound
	}
	// MarkRange reads every run the range reaches before it writes anything, so a run that
	// refuses the mark refuses the whole write.
	for _, span := range spans {
		if !markAllowedInTextblock(mark.Type, span.textblock) {
			return nil, &MarkNotAllowedError{Mark: mark.Type, Textblock: span.textblock, At: span.From}
		}
	}
	out := shallowCopy(doc)
	// The runs are written from the last back, so a split that gives one parent more children
	// leaves the child indexes of the spans before it where the document put them.
	for index := len(spans) - 1; index >= 0; index-- {
		span := spans[index]
		parent := copiedPath(doc, out, span.path)
		held := parent.Children[span.first : span.first+span.count]
		parent.Children = slices.Concat(parent.Children[:span.first], markedSpanRuns(held, span.From, r, mark), parent.Children[span.first+span.count:])
	}
	return out, nil
}

// treeTextSpan is one Yjs text of the document a tree reads as: a run of text nodes standing side
// by side under one parent, which a write of the tree stores as one text
// (createTypeFromTextNodes) and yTextRanges hands MarkRange as one span.
type treeTextSpan struct {
	Range
	// textblock is the paragraph, heading or code block holding the run, and "" outside one, as
	// yFragmentLocations names the textblock of a text.
	textblock string
	// path is the path from the document to the parent holding the run, first the index of the
	// first text node of the run among that parent's children, and count how many there are.
	path  []int
	first int
	count int
}

// markedTextSpans is every text run of doc the range r overlaps, in document order: the spans
// MarkRange formats, which are the texts ending past r.From and beginning before r.To. It reads
// doc only as far as r reaches - the first run beginning at or past r's end ends it - so a mark
// costs nothing in proportion to the document beyond it.
func markedTextSpans(doc *Node, r Range) []treeTextSpan {
	finder := textSpanFinder{r: r}
	finder.children(doc, nil, 0, "")
	return finder.spans
}

// textSpanFinder collects those spans as it walks the tree, counting positions as the position
// walk counts them (measure).
type textSpanFinder struct {
	r     Range
	spans []treeTextSpan
	// done says the walk has passed the range and needs no more of the document.
	done bool
	// open is the run of text nodes the walk stands in, and holding says there is one.
	open    treeTextSpan
	holding bool
}

// children walks parent's children from the ProseMirror position pos, inside the textblock
// holding them, and answers the position after them.
func (f *textSpanFinder) children(parent *Node, path []int, pos int, textblock string) int {
	for index, child := range parent.Children {
		if f.done {
			return pos
		}
		if child == nil {
			continue
		}
		if child.Type == "text" {
			end := pos + text.Units16(child.Text)
			if !f.holding {
				f.open = treeTextSpan{Range: Range{From: pos}, textblock: textblock, path: path, first: index}
				f.holding = true
			}
			f.open.To, f.open.count = end, f.open.count+1
			pos = end
			continue
		}
		f.close()
		if f.done || pos >= f.r.To {
			f.done = true
			return pos
		}
		if isOpaqueNode(child) {
			// A leaf's children take no position and hold no text a mark reaches, as the position
			// walk and yFragmentLocations leave them unread, and a block no edit read holds none
			// the tree can reach either: both take the positions their size gives them.
			pos += nodeSize(child)
			continue
		}
		inner := textblock
		switch child.Type {
		case "paragraph", "heading", "code_block":
			inner = child.Type
		}
		pos = f.children(child, append(path, index), pos+1, inner) + 1
	}
	f.close()
	return pos
}

// close ends the run of text nodes open: it is kept where r overlaps it, and a run beginning at or
// past r's end ends the walk. A run of no width is no span, as yTextRanges leaves an empty Yjs
// text out.
func (f *textSpanFinder) close() {
	if !f.holding {
		return
	}
	span := f.open
	f.holding, f.open = false, treeTextSpan{}
	switch {
	case span.From == span.To:
	case span.From >= f.r.To:
		f.done = true
	case span.To <= f.r.From:
	default:
		span.path = slices.Clone(span.path)
		f.spans = append(f.spans, span)
	}
}

// markedSpanRuns is the text nodes of one span with mark written over the part of r they cover,
// from the span's first position: each node split at the range's ends, the covered part under the
// mark, and the parts the write left beside a run under equal marks joined to it, which is what a
// read makes of the runs the format left in the Yjs text.
//
// Two runs the write did not touch stay apart, as the read leaves them: adjacent runs under equal
// marks are one run already, save where a string embed stands beside a run it reads alike, which
// a read never joins to its neighbour and a tree does not tell from a run. A block whose text
// holds an embed sends a write down the whole path of its own (ReadBlockInTransaction's flag), so
// no agent edit marks one.
func markedSpanRuns(nodes []*Node, from int, r Range, mark Mark) []*Node {
	out := make([]*Node, 0, len(nodes)+2)
	// written says, for each node out holds, whether the write made it: the join reaches those
	// alone.
	written := make([]bool, 0, len(nodes)+2)
	keep := func(node *Node, wrote bool) {
		out, written = append(out, node), append(written, wrote)
	}
	pos := from
	for _, node := range nodes {
		end := pos + text.Units16(node.Text)
		lo, hi := max(r.From, pos), min(r.To, end)
		if lo >= hi {
			// A run the range does not reach is the document's own node, shared by pointer.
			keep(node, false)
			pos = end
			continue
		}
		left, rest := splitAt16(node.Text, lo-pos)
		covered, right := splitAt16(rest, hi-lo)
		if left != "" {
			keep(textRunOf(node, left, cloneMarks(node.Marks)), true)
		}
		keep(textRunOf(node, covered, marksWith(node.Marks, mark)), true)
		if right != "" {
			keep(textRunOf(node, right, cloneMarks(node.Marks)), true)
		}
		pos = end
	}
	return joinedRuns(out, written)
}

// textRunOf is one text node of a run: text under marks, of the node it was split from.
func textRunOf(node *Node, text string, marks []Mark) *Node {
	return &Node{Type: node.Type, Attrs: cloneAttrs(node.Attrs), Text: text, Marks: marks}
}

// joinedRuns joins each run the write made to a neighbour carrying equal marks, as a read joins
// the runs of one Yjs text under equal attributes: the run the write marked stands beside a run
// that carried the mark already, and the read serves the two as one node.
func joinedRuns(nodes []*Node, written []bool) []*Node {
	for index := 1; index < len(nodes); {
		if (!written[index-1] && !written[index]) || !marksEqual(nodes[index-1].Marks, nodes[index].Marks) {
			index++
			continue
		}
		nodes[index-1] = textRunOf(nodes[index-1], nodes[index-1].Text+nodes[index].Text, nodes[index-1].Marks)
		written[index-1] = true
		nodes, written = slices.Delete(nodes, index, index+1), slices.Delete(written, index, index+1)
	}
	return nodes
}

// marksWith is marks with mark written over them, as formatting a Yjs text with the mark's
// attribute leaves the run's attribute set: a mark held under the same attribute key
// (markAttributeKey) is replaced - a link written over a link, a record mark written twice - every
// other mark stays, and the mark itself is the mark a read builds from the attribute the format
// wrote, in the order a read sorts them.
func marksWith(marks []Mark, mark Mark) []Mark {
	key := markAttributeKey(mark)
	out := make([]Mark, 0, len(marks)+1)
	for _, held := range marks {
		if markAttributeKey(held) != key {
			out = append(out, Mark{Type: held.Type, Attrs: cloneMarkAttrs(held.Attrs)})
		}
	}
	out = append(out, Mark{Type: yattrToMarkName(key), Attrs: cloneMarkAttrs(mark.Attrs)})
	sortMarks(out)
	return out
}

// splitAt16 is value cut at the UTF-16 unit offset at, as ygo cuts a text's item there
// (crdt.ContentString.Splice): a cut inside a surrogate pair leaves a U+FFFD on each side of it,
// so neither half holds half a character, which is what Yjs does and what a read of the cut text
// then serves.
func splitAt16(value string, at int) (left, right string) {
	index, splits := text.DisplayByte16(value, at)
	if !splits {
		return value[:index], value[index:]
	}
	const replacement = "\uFFFD"
	_, width := utf8.DecodeRuneInString(value[index:])
	return value[:index] + replacement, replacement + value[index+width:]
}
