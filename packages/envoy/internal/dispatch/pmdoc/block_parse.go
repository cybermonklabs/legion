package pmdoc

import (
	"errors"
	"fmt"
	"strings"

	"github.com/yuin/goldmark/ast"
)

// The touched-block parse of INFRA-7453 (its plan, section 5, P4): the bytes one whole render
// wrote for a top-level block, parsed at that block's position, read as the whole document's
// parse reads them there. A write then parses what it touched and no other block, and takes
// every other block's measure from the layout the render recorded (blockRecord).

// blockMeasure is what one parse of a top-level block's bytes counted of them, each count what
// the whole document's parse counts there (measureMarkdown).
type blockMeasure struct {
	// weight is the elements the bytes make (nodeWeight), nodes the nodes goldmark made reading
	// them, which the parse's guard counts, and padding the cells it padded their tables' short
	// rows with.
	weight, nodes, padding int
	// read is the parse's refusal, nil where the bytes read back, and paddingRefused says that
	// refusal is the cells padding their tables' short rows would add and no other shape.
	read           error
	paddingRefused bool
	// counted says the parse built the whole tree: it refused nothing and its guard did not stop
	// it, so weight is what the bytes weigh (MeasureDocument's Counted, for one block).
	counted bool
}

// blockReadingBudget is what one parse of a top-level block's bytes may spend: a read-back's
// limit for the cells it pads, since the bytes are a rendering's and the short rows it pads are
// the tree's own (readBackBudget), and a document's element limit for the guard that stops a
// parse before goldmark builds more of a tree than a write may store. It weighs every node it
// reads and refuses none past that limit (elementCount.measuring): the blocks of a document
// together are held to it, by the caller that sums them (Layout.Measure).
func blockReadingBudget() *WriteBudget {
	budget := &WriteBudget{limit: maxSpanCells, scope: "this read-back", elements: newElementCount(MaxDocumentElements)}
	budget.elements.measuring = true
	return budget
}

// readRenderingBlock reads markdown, the bytes one whole render wrote for a top-level block of a
// document, as the whole document's parse reads them there: the block's own top-level nodes, and
// what the parse counted of them.
//
// first says the block opens the document, where front matter is recognised and charged nothing,
// as the whole parse recognises and charges it; every other block is read with front-matter
// recognition off, so `---\nx\n---` reads there as a rule and a heading, as it does after a
// block of the document. standIns is a definition for each of the document's footnote labels
// markdown calls, written after it (blockStandIns, callDefinitions), so each call reads as the
// reference the document reads it as; the nodes they make are left out of the answer, and they
// charge the counts nothing (elementCount.standIn).
//
// The nodes answered are the caller's own, and carry only the block ids the markdown names: a
// read-back compares no block id (readDifference), and minting one for every node of every block
// would cost a write more than the parse does.
func readRenderingBlock(markdown string, first bool, standIns string) ([]*Node, blockMeasure) {
	if markdown == "" {
		// A block the render wrote nothing for - an empty paragraph, which it writes as nothing -
		// reads as no node, as it reads in the whole document's parse.
		return nil, blockMeasure{counted: true}
	}
	source := nulAsReplacement(markdown)
	full := source
	budget := blockReadingBudget()
	if standIns != "" {
		full = source + standIns
		rest := 0
		if first {
			_, rest, _ = parseFrontmatterBlock([]byte(full))
		}
		budget.elements.standIn = len(source) - rest
	}
	var starts []int
	doc, err := parseMarkdown(full, fromStart, first, budget, func(doc *Node, root ast.Node, _ []byte, rest int) {
		starts = sourceStarts(doc, root, rest)
	})
	measure := blockMeasure{
		nodes:          budget.elements.nodes,
		padding:        budget.cells,
		read:           err,
		paddingRefused: errors.Is(err, ErrTablePadding),
	}
	if err != nil {
		return nil, measure
	}
	measure.weight = budget.elements.made
	measure.counted = budget.elements.nodes <= nodeGuard*budget.elements.limit
	return blockNodes(doc, starts, len(source)), measure
}

// blockStandIns is the stand-in definitions one block's bytes are read with: a definition for
// each of the document's labels, which labels keys, that the bytes write as a call
// (FootnoteLabelKeys.Written), spelled as the renderer spells a label
// (WithStandInDefinitions).
func blockStandIns(markdown string, labels FootnoteLabelKeys) string {
	return WithStandInDefinitions("", labels.Written(markdown))
}

// blockNodes is the top-level nodes of doc, one block's bytes parsed, that those bytes made:
// every node starting before boundary, the byte the stand-in definitions written after them
// begin at. A node the parse converted from no block of the source - the empty paragraph of a
// document with no blocks - starts nowhere and is the block's own.
func blockNodes(doc *Node, starts []int, boundary int) []*Node {
	return nodesBefore(doc.Children, starts, boundary)
}

// nodesBefore is the nodes of one parse that start before boundary, starts being where each of
// them starts in the bytes parsed: the nodes one block's bytes made, where boundary is the byte
// the next block's bytes or the stand-in definitions begin at. A node that starts nowhere, which
// the parse converted from no block of the source, stands before every boundary.
func nodesBefore(nodes []*Node, starts []int, boundary int) []*Node {
	for index, start := range starts {
		if start >= boundary {
			return nodes[:index]
		}
	}
	return nodes
}

// ParseRenderingFragment is the document markdown reads as, the bytes a render wrote for one
// top-level block, read as ParseRendering reads them where that block stands: front matter is
// recognised only where frontMatter says, which holds of a document's first block and of no
// other, so `---\nx\n---` reads as front matter there and as a rule and a heading anywhere
// after a block. It stamps an id on every block the markdown leaves without one, as
// ParseRendering does.
//
// It is read with no stand-in definition, since the caller names no label: a call of a label
// the block's own bytes do not define reads as the text it is, where the whole document's parse
// reads it as a reference to a definition another block holds. A write reads its blocks with
// the labels the layout keeps (Layout.ParseBlocks), which gives each of them the reading the
// whole document gives it.
func ParseRenderingFragment(markdown string, frontMatter bool) (*Node, error) {
	nodes, measure := readRenderingBlock(markdown, frontMatter, "")
	if measure.read != nil {
		return nil, measure.read
	}
	doc := &Node{Type: "doc", Children: nodes}
	if len(doc.Children) == 0 {
		doc.Children = []*Node{{Type: "paragraph"}}
	}
	ensureBlockIDs(doc, mintBlockID)
	return doc, nil
}

// ParseBlocks is the top-level nodes the blocks touched of markdown, the rendering l was
// recorded with, read as the whole document's ParseRendering reads them: each block's bytes
// parsed at that block's position with the document's footnote labels (readRenderingBlock), in
// the order of touched, which is ascending. No untouched block is parsed. The error is the
// refusal of the whole parse of those bytes.
//
// A document holding text the renderer writes as it stands (blockVerbatimText) is parsed whole
// instead: such text can change how the blocks after it read - an unterminated `<!--` takes them
// into its HTML block, a front-matter node holding `- one` joins the list after it - so no block
// of it reads as its own bytes alone. An agent edit of such a document renders and reads it
// whole for that reason (the plan's P7), so no write takes that path.
func (l *Layout) ParseBlocks(markdown string, touched []int) ([]*Node, error) {
	if l == nil || len(l.ends) == 0 {
		return nil, fmt.Errorf("%w: the layout records no block", ErrSchema)
	}
	if !l.measuredBlocks {
		return parseRenderingWhole(markdown, l, touched)
	}
	keys := l.footnoteKeys()
	var nodes []*Node
	for _, index := range touched {
		if index < 0 || index >= len(l.ends) {
			return nil, fmt.Errorf("%w: block %d of %d", ErrSchema, index, len(l.ends))
		}
		if markdown == "" {
			// A document the render wrote nothing for reads as the one empty paragraph a parse
			// gives a document with no block (parseMarkdown), and that is its first block.
			nodes = append(nodes, &Node{Type: "paragraph"})
			continue
		}
		start := l.start(index)
		bytes := markdown[start:l.ends[index]]
		read, measure := readRenderingBlock(bytes, index == 0, blockStandIns(bytes, keys))
		if measure.read != nil {
			return nil, atBlockLine(measure.read, markdown, start)
		}
		nodes = append(nodes, read...)
	}
	return nodes, nil
}

// parseRenderingWhole is ParseBlocks of a document no block of which reads as its own bytes
// alone: the whole markdown parsed, and the touched blocks' nodes of that parse.
func parseRenderingWhole(markdown string, l *Layout, touched []int) ([]*Node, error) {
	groups, err := renderingGroups(markdown, l)
	if err != nil {
		return nil, err
	}
	var nodes []*Node
	for _, index := range touched {
		if index < 0 || index >= len(groups) {
			return nil, fmt.Errorf("%w: block %d of %d", ErrSchema, index, len(groups))
		}
		nodes = append(nodes, groups[index]...)
	}
	return nodes, nil
}

// renderingGroups is the whole parse of markdown, the rendering l was recorded with, as
// ParseRendering reads it, its top-level nodes grouped by the block whose bytes each one starts
// in. A node that starts at no byte is the first block's.
func renderingGroups(markdown string, l *Layout) ([][]*Node, error) {
	var starts []int
	tree, err := parseMarkdown(markdown, fromStart, true, readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), markdown)
	})
	if err != nil {
		return nil, err
	}
	groups := make([][]*Node, len(l.ends))
	if len(groups) == 0 {
		return groups, nil
	}
	for index, child := range tree.Children {
		block := 0
		for block < len(l.ends)-1 && starts[index] > int(l.ends[block]) {
			block++
		}
		groups[block] = append(groups[block], child)
	}
	return groups, nil
}

// atBlockLine is err, the refusal of a parse of one block's bytes, as the whole document's parse
// names it: a refusal that names a line (nestingError) names the line of markdown the block
// starts at, counted only where such a refusal was made, so a parse that refuses nothing counts
// no line.
func atBlockLine(err error, markdown string, start int) error {
	nesting := nestingError{}
	if !errors.As(err, &nesting) {
		return err
	}
	nesting.line += strings.Count(markdown[:start], "\n")
	return nesting
}
