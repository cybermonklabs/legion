package pmdoc

import (
	"errors"
	"fmt"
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
// (parseMarkdown) is the whole document's, which ParseBlocks gives its first block where no block
// of it reads as a node.
func readRenderingBlock(markdown string, first bool, standIns string) ([]*Node, blockMeasure) {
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
	doc, err := parseMarkdown(blockReader, full, fromStart, keepLeadingMark, first, "", budget, func(doc *Node, root ast.Node, _ []byte, rest int, _ markdownOffsets) {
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
// the order of touched, which is ascending. No untouched block is parsed.
//
// The error is the refusal of the whole parse of markdown, which ParseBlocks returns by running
// that parse wherever it would refuse (wholeParseRefuses): where a block's own record holds a
// refused read, where the padding of its blocks' tables passes a read-back's budget together,
// where two of its blocks' labels fold to one key, and where a touched block refuses at its
// place. So the refusal is the whole parse's own, its stage, line and running totals with it, and
// a detection that fires where the whole parse succeeds costs that parse and answers its nodes.
//
// A document no block of which reads as its own bytes alone is parsed whole too
// (measuredBlocks): one holding a block of text the renderer writes as it stands that does not
// read back at its place (blockVerbatimText) - an unterminated `<!--` takes the blocks after it
// into its HTML block, a front-matter node holding `- one` joins the list after it - and one
// whose first block opens front matter its own bytes leave open. So is one whose records are not
// measured (MeasureBlocks), which say nothing yet of where its whole parse refuses.
func (l *Layout) ParseBlocks(markdown string, touched []int) ([]*Node, error) {
	if l == nil || len(l.ends) == 0 {
		return nil, fmt.Errorf("%w: the layout records no block", ErrSchema)
	}
	if !l.measuredBlocks || !l.BlocksMeasured() || l.wholeParseRefuses() {
		return parseRenderingWhole(markdown, l, touched)
	}
	keys := l.footnoteKeys()
	var nodes []*Node
	for _, index := range touched {
		if index < 0 || index >= len(l.ends) {
			return nil, fmt.Errorf("%w: block %d of %d", ErrSchema, index, len(l.ends))
		}
		bytes := markdown[l.start(index):l.ends[index]]
		read, measure := readRenderingBlock(bytes, index == 0, blockStandIns(bytes, keys))
		if measure.read != nil {
			return parseRenderingWhole(markdown, l, touched)
		}
		if index == 0 && len(read) == 0 && (markdown == "" || l.readsNoNode()) {
			// A document no block of which reads as a node - one the render wrote nothing for,
			// or one of empty paragraphs and paragraphs holding only a line feed - reads as the one
			// empty paragraph a parse gives a document with no block (parseMarkdown), and that
			// is its first block's, as the whole parse groups it (renderingGroups).
			read = []*Node{{Type: "paragraph"}}
		}
		nodes = append(nodes, read...)
	}
	return nodes, nil
}

// readsNoNode reports whether no block of l reads as a node at its place: every record's count
// of the nodes its bytes read as (blockRecord.c) is 0.
func (l *Layout) readsNoNode() bool {
	for _, record := range l.recorded().blocks {
		if record.c != 0 {
			return false
		}
	}
	return true
}

// wholeParseRefuses reports whether the blocks' records say the whole parse of l's rendering
// may refuse, which is where ParseBlocks runs that parse for its refusal: a block whose own read
// at its place refused (no blockReadsBack, a padding refusal among them), a sum of the cells the
// blocks' tables pad past a read-back's budget, which the whole parse charges as one running
// total, or two labels its blocks' parses define that fold to one key (folded), where each block
// can read alone while the whole parse resolves a call otherwise or refuses it. Each record's
// padding saturates (saturatedCount) and the sum is taken in int64, so no count wraps small.
func (l *Layout) wholeParseRefuses() bool {
	if l.folded {
		return true
	}
	var padding int64
	for _, record := range l.recorded().blocks {
		if record.flags&blockReadsBack == 0 {
			return true
		}
		padding += int64(record.padding)
	}
	return padding > maxSpanCells
}

// parseRenderingWhole is ParseBlocks of a document no block of which reads as its own bytes
// alone, or whose whole parse may refuse: the whole markdown parsed, and the touched blocks'
// nodes of that parse, or that parse's refusal.
func parseRenderingWhole(markdown string, l *Layout, touched []int) ([]*Node, error) {
	groups, _, err := renderingGroups(markdown, l)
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
