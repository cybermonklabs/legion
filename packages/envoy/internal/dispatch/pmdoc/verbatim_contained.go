package pmdoc

import (
	"fmt"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
)

// The narrowed reading of R1's seventh case (dispatch://INFRA-7453, the plan's section 19). The
// trigger stays the writer rule of P7 (VerbatimTextCause): a block holding a front-matter node's
// text, an inline HTML node's value, an attribute the renderer writes as it stands or a code
// span across lines. The narrowing asks one thing more of such a block before it declines an
// edit's splice: whether its own rendering, read at its place in the document with the footnote
// labels the blocks' own parses define and together with the block that follows it, is refused,
// does not read back as the block as written, or changes how the following block reads. A block
// whose text written as it stands reads back so changes how no other block reads, and takes the
// splice.
//
// The block that follows is read with it because a start of a block of HTML of kinds 1, 2, 3, 4
// and 5 outlives a blank line (HTMLBlockStartOutlivingABlankLine): an open `<pre>`, `<script>`,
// `<style>` or `<textarea>` tag, an unclosed `<!--`, `<?`, `<!` and a letter, or `<![CDATA[`
// takes every line up to its own end marker, so a block holding one can read back by itself and
// still swallow the block after it. The document's last block has no follower and is read by
// itself.
//
// Nothing here decides a splice yet. The narrowing is wired into the layout once R1's narrowed
// words are approved; until then these two functions serve the measurement alone, which posts
// the share of a window's agent edits the narrowed flag would hold before the words go up
// (`envoy-dispatch agent-edit-share`, the plan's section 19). The narrowing then builds the
// layout's bit from the same per-block compare, so the diagnostic and the splice read one rule.
//
// A state of that measurement comes in one of two readings, and each has its function here:
//
//   - NarrowedVerbatimBlocks, for a state read as the tree it stands as: the tree is rendered,
//     and each block the writer rule marks is read at its place in that rendering;
//   - NarrowedMarkdownBlocks, for a state read only as the stored markdown of the version
//     standing at its cursor: that markdown's parse is rendered again, and a block the writer
//     rule marks whose bytes the new rendering changes is marked.
//
// Two footnote labels that the parser reads as one are R1's first case, not the seventh, so
// neither function marks a block for them: each answers them apart, and the measurement counts
// the documents and requests that hold them outside the seventh case's share.

// NarrowedVerbatimBlocks is the top-level blocks of tree that the narrowed flag marks, ascending,
// whether the blocks' parses define two footnote labels that the parser reads as one, and the
// refusal of the render that reads them, which leaves a state of the measurement uncertain.
//
// It renders tree (RenderWithLayout) and reads each top-level block's bytes at that block's place
// in the rendering, on the read-back budget: the document's first block as the document's start,
// every other with front-matter recognition off, with a stand-in definition of each label the
// blocks' own parses define, written from the label's own source bytes, which the renderer wrote
// and no reader re-escapes. Each marked block is read together with the block that follows it,
// from the marked block's start through the follower's end, and is marked where that parse is
// refused, where the marked block's own nodes do not read back as the block as written
// (readDifference, nothing skipped but what the renderer never writes), or where the follower's
// nodes differ from the nodes it makes read by itself at its place. The document's last block,
// and one the render wrote nothing for a follower of, is read by itself.
//
// A front-matter node keeps the rule P7 gives it, since the parse of a block alone cannot see
// what the document's own parse makes of it: a first one is marked unless closed front matter
// covers its whole rendering, where the writer rule marks it not at all (closedFrontMatter),
// and one after any other block is marked always. The compare says as much of a later one, whose
// `---` reads there as a rule and whose later lines read as markdown, but of the first it says
// nothing: a read-back compares a front-matter node's kind and not its text (selfDifference
// reads a textblock's text alone), where the whole parse reads that text on to whatever line
// closes it.
//
// Where tree's first block opens front matter that its own bytes leave open - a first
// front-matter node the parser does not read whole, or a leading rule the renderer wrote `---` -
// which blocks lie inside that front matter, and so which definitions stand, can change through
// any later block's line, and no block reads as its own bytes alone. Such a document is read
// whole instead: its labels, its folded answer and its marks come from the whole ParseRendering
// of the rendering, which consumes the front matter to whatever line closes it. Where that whole
// parse is refused, every block the writer rule marks is marked, since none of them reads back.
func NarrowedVerbatimBlocks(tree *Node) (blocks []int, folded bool, err error) {
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		return nil, false, err
	}
	written := asWritten(tree)
	if len(layout.ends) != len(written.Children) {
		return nil, false, fmt.Errorf("the render recorded %d blocks of a document of %d", len(layout.ends), len(written.Children))
	}
	if len(written.Children) == 0 {
		return nil, false, nil
	}
	if opensFrontMatterItLeavesOpen(written.Children[0], markdown) {
		return narrowedByTheWholeParse(markdown, written, layout)
	}
	return narrowedByTheBlocks(markdown, written, layout)
}

// NarrowedMarkdownBlocks is the round-trip reading of markdown, the stored rendering M of one
// version: the top-level blocks of M's own parse that the narrowed flag marks, ascending,
// whether that parse's footnote definitions spell two labels the parser reads as one, and the
// refusal of the parse or of the render, which leaves the state uncertain.
//
// M is the rendering of the tree the version was written from, and where that tree read back,
// rendering M's parse gives M again. So M is parsed as the store reads it (ParseRendering's
// read-back budget), that parse is rendered again (RenderWithLayout), and each top-level node
// the writer rule marks is compared: its bytes in M, from the start of the line its block starts
// on to the start of the next block's line, against its bytes in the new rendering
// (SameRendering). A node whose bytes differ marks the state; a rendering equal to M, or one
// that differs only in nodes the rule does not mark, marks none.
//
// The folded answer comes from the same parse, each label as its source bytes spell it
// (goldmark's Ref, before decodeMarkdownText), read from goldmark's tree before pmdoc converts
// it: a parse that conversion then refuses still answers its labels, and the rendering of M's
// parsed tree writes each label from its decoded node and so could not show two spellings.
func NarrowedMarkdownBlocks(markdown string) (blocks []int, folded bool, err error) {
	var starts []int
	var labels []string
	tree, err := parseMarkdown(markdown, fromStart, true, readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), markdown)
		labels = sourceFootnoteLabels(root)
	})
	if err != nil {
		return nil, foldedLabels(renderingSourceLabels(markdown)), err
	}
	ensureBlockIDs(tree, mintBlockID)
	folded = foldedLabels(labels)
	rendering, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		return nil, folded, err
	}
	if len(layout.ends) != len(tree.Children) {
		return nil, folded, fmt.Errorf("the render recorded %d blocks of a parse of %d", len(layout.ends), len(tree.Children))
	}
	if SameRendering(rendering, markdown) {
		return nil, folded, nil
	}
	for index, block := range tree.Children {
		if VerbatimTextCause(block, index == 0) == "" {
			continue
		}
		stored, held := storedBlockBytes(markdown, starts, index)
		if !held || !SameRendering(stored, rendering[layout.start(index):layout.ends[index]]) {
			blocks = append(blocks, index)
		}
	}
	return blocks, folded, nil
}

// narrowedByTheBlocks is NarrowedVerbatimBlocks for a document whose blocks each read as their
// own bytes at their own place: every block's parse reports the labels its footnote definitions
// define, which fixes the document's label set, and then each block the writer rule marks is
// read with the stand-ins of that set, together with the block that follows it, and compared
// with the block as written (narrowedReading.declines).
func narrowedByTheBlocks(markdown string, written *Node, layout *Layout) ([]int, bool, error) {
	reading, labels := readNarrowed(markdown, layout, len(written.Children))
	var blocks []int
	for index, block := range written.Children {
		if VerbatimTextCause(block, index == 0) == "" {
			continue
		}
		// A front-matter node the writer rule marks keeps P7's own rule, which the compare
		// cannot stand in for: see NarrowedVerbatimBlocks.
		if block.Type == "frontmatter" {
			blocks = append(blocks, index)
			continue
		}
		if reading.declines(block, index) {
			blocks = append(blocks, index)
		}
	}
	return blocks, foldedLabels(labels), nil
}

// narrowedReading is one document's rendering read for the narrowed flag: the bytes the render
// wrote, the layout that recorded them, and each top-level block read by itself at its place,
// which the compare of a marked block holds the block after it to.
type narrowedReading struct {
	markdown string
	layout   *Layout
	// blocks is how many top-level blocks the document holds, which is how many the layout
	// recorded.
	blocks int
	// alone holds each block's nodes read by itself at its place with no stand-in definition, and
	// refused whether that parse was refused.
	alone   [][]*Node
	refused []bool
	// standIns is a definition of each label the blocks' own parses define, written after a
	// block's bytes so that a call in them reads as the document reads it.
	standIns string
}

// readNarrowed reads each of the count top-level blocks of markdown, the rendering layout was
// recorded with, by itself at its place, and answers that reading and the labels the blocks' own
// footnote definitions define, as their source bytes spell them.
func readNarrowed(markdown string, layout *Layout, count int) (*narrowedReading, []string) {
	reading := &narrowedReading{
		markdown: markdown, layout: layout, blocks: count,
		alone: make([][]*Node, count), refused: make([]bool, count),
	}
	var labels []string
	for index := range count {
		nodes, _, defined, err := readBlockAtItsPlace(blockBytes(markdown, layout, index), index == 0, "")
		reading.alone[index], reading.refused[index] = nodes, err != nil
		labels = appendUnheldLabels(labels, defined)
	}
	reading.standIns = standInDefinitions(labels)
	return reading, labels
}

// aloneAt is the nodes block index makes read by itself at its place, and whether that parse was
// refused. A block whose bytes hold no `[^` is answered from the first pass, since a stand-in
// definition changes only a call; a first block that is closed front matter is read with no
// stand-in at all, since the writer rule marks no such block and the label pass writes none.
func (r *narrowedReading) aloneAt(index int) ([]*Node, bool) {
	own := blockBytes(r.markdown, r.layout, index)
	if r.standIns == "" || !strings.Contains(own, "[^") {
		return r.alone[index], r.refused[index]
	}
	nodes, _, _, err := readBlockAtItsPlace(own, index == 0, r.standIns)
	return nodes, err != nil
}

// declines reports whether block, the top-level block index of the document as it was written and
// one the writer rule marks, declines an edit's splice under the narrowed rule: its rendering,
// read at its place from its own start through the end of the block that follows it, is refused,
// the marked block's own nodes do not read back as the block as written, or the following block's
// nodes differ from the ones it makes read by itself at its place. The document's last block, and
// one whose follower the render wrote nothing for, has no follower to read and is read by itself.
func (r *narrowedReading) declines(block *Node, index int) bool {
	own := blockBytes(r.markdown, r.layout, index)
	bytes, next := own, index+1
	follows := next < r.blocks && blockBytes(r.markdown, r.layout, next) != ""
	if follows {
		bytes = r.markdown[r.layout.start(index):r.layout.ends[next]]
	}
	standIns := ""
	if r.standIns != "" && strings.Contains(bytes, "[^") {
		standIns = r.standIns
	}
	nodes, starts, _, err := readBlockAtItsPlace(bytes, index == 0, standIns)
	if err != nil {
		return true
	}
	if follows {
		// The follower's bytes begin after the marked block's and the blank line between them,
		// counted in the source the parse read, which writes U+0000 as U+FFFD.
		mine := nodesBefore(nodes, starts, len(nulAsReplacement(own))+len("\n\n"))
		alone, refused := r.aloneAt(next)
		if refused || readDifference(blocksAlone(alone), blocksAlone(nodes[len(mine):]), skip{}) != "" {
			return true
		}
		nodes = mine
	}
	return readDifference(blockAlone(block), blocksAlone(nodes), skip{}) != ""
}

// narrowedByTheWholeParse is NarrowedVerbatimBlocks for a document whose first block opens front
// matter that its own bytes leave open: the whole rendering is parsed once, its top-level nodes
// are grouped by the block whose bytes each starts in, and each block the writer rule marks is
// compared with its own group. A refused parse marks every block the rule marks.
func narrowedByTheWholeParse(markdown string, written *Node, layout *Layout) ([]int, bool, error) {
	groups, labels, err := wholeRenderingBlocks(markdown, layout)
	var blocks []int
	for index, block := range written.Children {
		if VerbatimTextCause(block, index == 0) == "" {
			continue
		}
		// A front-matter node the writer rule marks keeps P7's own rule, which the compare
		// cannot stand in for: see NarrowedVerbatimBlocks.
		if block.Type == "frontmatter" {
			blocks = append(blocks, index)
			continue
		}
		if err != nil || readDifference(blockAlone(block), blocksAlone(groups[index]), skip{}) != "" {
			blocks = append(blocks, index)
		}
	}
	return blocks, foldedLabels(labels), nil
}

// opensFrontMatterItLeavesOpen reports whether first, the first block of the document markdown is
// the rendering of, opens front matter that its own bytes do not close: a front-matter node the
// parser does not read whole as closed front matter, or a rule the renderer wrote `---`, which it
// writes `***` wherever that opener would be misread (renderBlocks). Front matter opens on a
// document's first line alone, so no later block opens any.
func opensFrontMatterItLeavesOpen(first *Node, markdown string) bool {
	switch first.Type {
	case "frontmatter":
		return !closedFrontMatter(first)
	case "hr":
		return strings.HasPrefix(markdown, "---")
	}
	return false
}

// blockBytes is the bytes the render wrote for the top-level block index of markdown.
func blockBytes(markdown string, layout *Layout, index int) string {
	return markdown[layout.start(index):layout.ends[index]]
}

// blockAlone is the document one top-level block as written makes, which the block's own parse
// is compared with (readDifference).
func blockAlone(block *Node) *Node {
	return blocksAlone([]*Node{block})
}

// blocksAlone is the document a run of top-level nodes makes, the other side of that compare.
func blocksAlone(blocks []*Node) *Node {
	return &Node{Type: "doc", Children: blocks}
}

// readBlockAtItsPlace reads markdown, the bytes one whole render wrote for a top-level block or
// for that block and the block after it, as the whole document's parse reads them there, on a
// read-back's budget (readBackBudget), which holds no element limit, so the node guard stops no
// parse of it: the top-level nodes those bytes make, as readRenderingBlock answers them, where
// each of those nodes starts in the bytes read, and the labels their own footnote definitions
// define, as their source bytes spell them.
//
// first says the bytes open the document, where front matter is recognised. standIns is written
// after them and the nodes it makes are left out of the answer, as the layout's own reading
// leaves them out (blockNodes); the labels answered are the bytes' own, and are none where
// standIns writes definitions of its own.
func readBlockAtItsPlace(markdown string, first bool, standIns string) ([]*Node, []int, []string, error) {
	if markdown == "" {
		// A block the render wrote nothing for - an empty paragraph, which it writes as
		// nothing - reads as no node, as it reads in the whole document's parse.
		return nil, nil, nil, nil
	}
	source := nulAsReplacement(markdown)
	var starts []int
	var labels []string
	doc, err := parseMarkdown(source+standIns, fromStart, first, readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int) {
		starts = sourceStarts(doc, root, rest)
		if standIns == "" {
			labels = sourceFootnoteLabels(root)
		}
	})
	if err != nil {
		return nil, nil, nil, err
	}
	nodes := blockNodes(doc, starts, len(source))
	return nodes, starts[:len(nodes)], labels, nil
}

// wholeRenderingBlocks is the whole parse of markdown, the rendering layout was recorded with, as
// ParseRendering reads it: its top-level nodes grouped by the block whose bytes each one starts
// in, as renderingGroups groups them, and the labels its footnote definitions define as their
// source bytes spell them. A refused parse answers no group and the labels its blocks alone
// define, which a reading of the source finds whatever conversion makes of them.
func wholeRenderingBlocks(markdown string, layout *Layout) ([][]*Node, []string, error) {
	var starts []int
	var labels []string
	tree, err := parseMarkdown(markdown, fromStart, true, readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), markdown)
		labels = sourceFootnoteLabels(root)
	})
	if err != nil {
		return nil, renderingSourceLabels(markdown), err
	}
	groups := make([][]*Node, len(layout.ends))
	for index, child := range tree.Children {
		block := 0
		for block < len(groups)-1 && starts[index] > int(layout.ends[block]) {
			block++
		}
		groups[block] = append(groups[block], child)
	}
	return groups, labels, nil
}

// renderingSourceLabels is the labels the footnote definitions of markdown's blocks define, as
// their source bytes spell them, read from goldmark's tree alone: the reading left where the
// conversion of that tree is refused, which a call matching no definition raises.
func renderingSourceLabels(markdown string) []string {
	source := []byte(nulAsReplacement(markdown))
	_, rest, unclosed := parseFrontmatterBlock(source)
	root, err := blockReader.parse(source[rest:], unclosed, readBackBudget(), fromStart)
	if err != nil {
		return nil
	}
	return sourceFootnoteLabels(root)
}

// sourceFootnoteLabels is the label of each footnote definition root holds, at any depth, as the
// source bytes of the parse spell it (goldmark's Ref, before decodeMarkdownText), each once and
// in the order the parse found them: the labels the whole parse matches a call against
// (footnoteDefinitionsOf), which the renderer's own spelling of a definition wrote.
func sourceFootnoteLabels(root ast.Node) []string {
	var labels []string
	var walk func(ast.Node)
	walk = func(node ast.Node) {
		if definition, ok := node.(*extensionast.Footnote); ok {
			if label := string(definition.Ref); !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
		for child := node.FirstChild(); child != nil; child = child.NextSibling() {
			walk(child)
		}
	}
	walk(root)
	return labels
}

// appendUnheldLabels is labels with each of more it does not hold already, in order.
func appendUnheldLabels(labels, more []string) []string {
	for _, label := range more {
		if !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	return labels
}

// standInDefinitions is the stand-in definitions a block is read at its place with: a blank line
// and `[^label]: x` for each of labels, the label written as its source bytes spell it, which is
// as the renderer wrote it in the rendering these labels were read from. It writes no escape of
// its own (WithStandInDefinitions re-escapes a decoded label), since the whole parse matches a
// call by the definition's bytes.
func standInDefinitions(labels []string) string {
	if len(labels) == 0 {
		return ""
	}
	size := 0
	for _, label := range labels {
		size += len("\n\n[^]: x") + len(label)
	}
	var written strings.Builder
	written.Grow(size)
	for _, label := range labels {
		written.WriteString("\n\n[^")
		written.WriteString(label)
		written.WriteString("]: x")
	}
	return written.String()
}

// foldedLabels reports whether labels, the labels a document's parses define as their source
// bytes spell them, hold two spellings that differ and that the parser reads as one: it matches a
// call by its exact bytes first, and else by the first definition in document order whose
// case-folded label matches (FootnoteLabelKey), so two such labels make a document whose blocks
// each read alone while the whole parse resolves a call otherwise, or refuses it. That is R1's
// first case, a footnote label added or removed or two that fold to one key, and no block is
// marked for it.
func foldedLabels(labels []string) bool {
	if len(labels) < 2 {
		return false
	}
	held := make(map[string]string, len(labels))
	for _, label := range labels {
		key := FootnoteLabelKey(label)
		spelling, seen := held[key]
		if seen && spelling != label {
			return true
		}
		held[key] = label
	}
	return false
}

// storedBlockBytes is the bytes of the top-level block index in markdown, a stored rendering,
// from the start of the line its block starts on to the start of the next block's line, the
// blank line between them included, which SameRendering takes off. starts are the source starts
// of markdown's own parse; a block that starts at no byte of it is held by none.
func storedBlockBytes(markdown string, starts []int, index int) (string, bool) {
	if index >= len(starts) || starts[index] < 0 {
		return "", false
	}
	to := len(markdown)
	if index+1 < len(starts) && starts[index+1] >= 0 {
		to = startOfLine(markdown, starts[index+1])
	}
	return markdown[startOfLine(markdown, starts[index]):to], true
}

// startOfLine is the first byte of the line position stands on.
func startOfLine(markdown string, position int) int {
	for position > 0 && markdown[position-1] != '\n' {
		position--
	}
	return position
}
