package pmdoc

import (
	"errors"
	"strings"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The touched-block parse reads the bytes one whole render
// wrote for a top-level block at that block's position, as the whole document's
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
// first says the block opens the document, where one leading byte order mark is dropped and
// front matter is recognised and charged nothing, as the whole parse reads it; every other
// block keeps a leading U+FEFF as text and is read with front-matter recognition off, so
// `---\nx\n---` reads there as a rule and a heading, as it does after a block of the document.
// standIns is a definition for each of the document's footnote labels
// markdown calls, written after it (blockStandIns), so each call reads as the reference the
// document reads it as; the nodes they make are left out of the answer, and they charge the counts
// nothing (elementCount.standIn). A first block whose bytes front matter reads whole is read with
// none: its text holds no call, and a closing fence would take in the stand-ins' first line feed.
//
// The nodes answered are the caller's own, and carry only the block ids the markdown names: a
// read-back compares no block id (readDifference), and minting one for every node of every block
// would cost a write more than the parse does.
//
// Bytes that hold no block - an empty paragraph, which the render writes as nothing, or a
// paragraph holding only a line feed, which it writes as one - read as no node, as they read in
// the whole document's parse: the empty paragraph a parse gives a source with no block
// (parseMarkdown) is the whole document's, read from no block's bytes.
func readRenderingBlock(markdown string, first bool, standIns string) ([]*Node, blockMeasure) {
	return active.Load().readRenderingBlock(markdown, first, standIns)
}

func (m *compiledManifest) readRenderingBlock(markdown string, first bool, standIns string) ([]*Node, blockMeasure) {
	if markdown == "" {
		return nil, blockMeasure{counted: true}
	}
	if first {
		markdown, _ = text.WithoutLeadingMark(markdown)
	}
	source := nulAsReplacement(markdown)
	full := source
	budget := blockReadingBudget()
	if standIns != "" {
		rest := 0
		if first {
			_, rest, _ = parseFrontmatterBlock([]byte(source + standIns))
		}
		if len(source) > rest {
			full = source + standIns
			budget.elements.standIn = len(source) - rest
		}
	}
	var starts []int
	noBlock := false
	doc, err := m.parseMarkdown(blockReader, full, fromStart, keepLeadingMark, first, "", budget, func(doc *Node, root ast.Node, _ []byte, rest int, _ markdownOffsets) {
		starts = sourceStarts(doc, root, rest)
		noBlock = root.FirstChild() == nil && rest == 0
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
	if noBlock {
		return nil, measure
	}
	return blockNodes(doc, starts, len(source)), measure
}

// blockStandIns is the stand-in definitions one block's bytes are read with: a definition for
// each of the labels the document's blocks' own parses define, which keys keys
// (keyFootnoteSources), that the bytes write as a call (FootnoteLabelKeys.Written), each written
// as its source bytes spell it (standInDefinitions), since the whole parse matches a call by
// those bytes.
func blockStandIns(markdown string, keys FootnoteLabelKeys) string {
	return standInDefinitions(keys.Written(markdown))
}

// sourceLabelsAt is the labels the footnote definitions of markdown, the bytes a render wrote for
// one top-level block or for the whole document, define read at their place (first saying they
// open the document, where front matter is recognised), at any depth, each as its source bytes
// spell it (sourceFootnoteLabels). Whether a line is a definition does not depend on any other
// definition, so the bytes are read alone, by goldmark's parse and on the read-back budget,
// which stops at no element count: a definition after the growth guard's stop is found too, and
// so is one in bytes conversion would refuse. A definition opens `[^label]:`, so bytes holding no
// `[^` or no `]:` define none and are not read.
func sourceLabelsAt(markdown string, first bool) []string {
	if !strings.Contains(markdown, "[^") || !strings.Contains(markdown, "]:") {
		return nil
	}
	return readSourceLabels(markdown, first)
}

func readSourceLabels(markdown string, first bool) (labels []string) {
	var err error
	defer recoverPanic(&labels, &err, "reading a block's footnote labels")
	if first {
		markdown, _ = text.WithoutLeadingMark(markdown)
	}
	source := []byte(nulAsReplacement(markdown))
	unclosed := false
	if first {
		var rest int
		_, rest, unclosed = parseFrontmatterBlock(source)
		source = source[rest:]
	}
	root, err := blockReader.parse(source, unclosed, readBackBudget(), fromStart)
	if err != nil {
		return nil
	}
	return sourceFootnoteLabels(root)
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
// the labels the layout keeps (blockStandIns), which gives each of them the reading the whole
// document gives it.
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

// renderingGroups is the whole parse of markdown, the rendering l was recorded with, as
// ParseRendering reads it, its top-level nodes grouped by the block whose bytes each one starts
// in, and the labels its footnote definitions define as their source bytes spell them. A node
// that starts at no byte is the first block's. The error is ParseRendering's refusal of markdown.
func renderingGroups(markdown string, l *Layout) ([][]*Node, []string, error) {
	var starts []int
	var labels []string
	tree, err := parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), offsets)
		labels = sourceFootnoteLabels(root)
	})
	if err != nil {
		return nil, nil, err
	}
	groups := make([][]*Node, len(l.ends))
	if len(groups) == 0 {
		return groups, labels, nil
	}
	block := 0
	for index, child := range tree.Children {
		group := 0
		if start := starts[index]; start >= 0 {
			if block > 0 && start <= int(l.ends[block-1]) {
				block = 0
			}
			for block < len(l.ends)-1 && start > int(l.ends[block]) {
				block++
			}
			group = block
		}
		groups[group] = append(groups[group], child)
	}
	return groups, labels, nil
}
