package pmdoc

import (
	"fmt"
	"slices"
	"strings"

	"github.com/yuin/goldmark/ast"
	extensionast "github.com/yuin/goldmark/extension/ast"
)

// The narrowed rule of R1's seventh case. The trigger stays the writer rule (VerbatimTextCause): a
// block holding a front-matter node's text, an inline HTML node's value, an attribute the renderer
// writes as it stands or a code span across lines. The narrowing asks one thing more of such a
// block before it declines an agent edit's splice: whether its own rendering, read at its place in
// the document with the footnote labels the blocks' own parses define and together with the block
// that follows it, is refused, does not read back as the block as written, or changes how the
// following block reads (pairDeclines). A block whose text written as it stands reads back so
// changes how no other block reads, and takes the splice; one that does not is flagged
// (blockVerbatimText), and an agent edit of a document holding a flagged block renders whole.
//
// The block that follows is read with it because a start of a block of HTML of kinds 1, 2, 3, 4
// and 5 outlives a blank line (HTMLBlockStartOutlivingABlankLine): an open `<pre>`, `<script>`,
// `<style>` or `<textarea>` tag, an unclosed `<!--`, `<?`, `<!` and a letter, or `<![CDATA[`
// takes every line up to its own end marker, so a block holding one can read back by itself and
// still swallow the block after it. The document's last block has no follower and is read by
// itself. An empty paragraph renders as nothing, so the follower is the next block that renders a
// byte.
//
// The layout decides the flag where it renders a block: a whole render for every block it marks
// (Layout.measure), a splice for each marked block it renders, for each kept marked block whose
// follower the splice changed, which it reads again from its retained rendering and its retained
// node as written, and for a kept block whose place as the document's first the splice changed
// (splicer.decide). Two places keep the rule of P7, since the parse of a block alone cannot see
// them: a front-matter node after any other block is flagged always, its `---` reading there as a
// rule and its lines as markdown, and a first one that the parser does not read whole as closed
// front matter opens front matter its own bytes leave open, under which no block reads as its own
// bytes alone: such a document is read whole (Layout.flagFromTheWholeParse) and takes no splice.
//
// Two footnote labels that the parser reads as one are R1's first case, not the seventh, so no
// block is flagged for them: the layout records them (Layout.folded) and takes no splice of such
// a document either.
//
// The measurement reads the same rule: NarrowedVerbatimBlocks for a state read as the tree it
// stands as, which is the layout's own flag, and NarrowedMarkdownBlocks for a state read only as
// the stored markdown of the version standing at its cursor.

// NarrowedVerbatimBlocks is the top-level blocks of tree that the narrowed flag marks, ascending,
// whether the blocks' parses define two footnote labels that the parser reads as one, and the
// refusal of the render that reads them, which leaves a state of the measurement uncertain.
//
// It is the layout's own answer (RenderWithLayout): each block the layout flags
// (blockVerbatimText) and the labels it records folded (Layout.folded), so the diagnostic and an
// agent edit's splice read one rule.
func NarrowedVerbatimBlocks(tree *Node) (blocks []int, folded bool, err error) {
	_, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		return nil, false, err
	}
	for index, flags := range layout.flags {
		if flags&blockVerbatimText != 0 {
			blocks = append(blocks, index)
		}
	}
	return blocks, layout.folded, nil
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
	tree, err := parseMarkdown(blockReader, markdown, fromStart, true, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int) {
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

// followerOf is the top-level block the narrowed rule reads block index of l's rendering together
// with: the next block whose rendering holds a byte, or -1 where none follows. An empty paragraph
// renders as nothing, so the line after the blank lines around it is the next such block's.
func (l *Layout) followerOf(index int) int {
	for next := index + 1; next < len(l.ends); next++ {
		if int(l.ends[next]) > l.start(next) {
			return next
		}
	}
	return -1
}

// declinesAt reports whether block, the top-level block index of l's document as written, which
// the writer rule marks, declines an agent edit's splice under the narrowed rule: a later
// front-matter node always (P7's own rule, whose `---` reads as a rule there), and any other block
// where pairDeclines says so of its rendering, read from markdown, l's rendering, with its
// follower (followerOf) and keys, the keys of the labels the document's blocks' parses define.
func (l *Layout) declinesAt(block *Node, markdown []byte, index int, keys FootnoteLabelKeys) bool {
	if block.Type == "frontmatter" {
		return true
	}
	start := l.start(index)
	follower := l.followerOf(index)
	if follower < 0 {
		return pairDeclines(block, string(markdown[start:l.ends[index]]), 0, index == 0, keys)
	}
	return pairDeclines(block, string(markdown[start:l.ends[follower]]), l.start(follower)-start, index == 0, keys)
}

// pairDeclines is the narrowed rule's compare of one marked block: pair is the bytes the render
// wrote for it, and where followerStart is not 0, the separator and the bytes of the block after it,
// which start there. It reads pair at the block's place (first saying it opens the document) on
// the read-back budget, which holds no element limit, so the growth guard stops no read of it,
// with a stand-in definition of each label of keys the bytes call (blockStandIns), and declines
// where that parse is refused, where the block's own nodes do not read back as block as written
// (readDifference, nothing skipped but what the renderer never writes), or where the follower's
// nodes differ from the nodes it makes read by itself at its place.
func pairDeclines(block *Node, pair string, followerStart int, first bool, keys FootnoteLabelKeys) bool {
	nodes, starts, _, err := readBlockAtItsPlace(pair, first, blockStandIns(pair, keys))
	if err != nil {
		return true
	}
	if followerStart > 0 {
		follower := pair[followerStart:]
		// The follower's nodes begin at its own bytes, counted in the source the parse read, which
		// writes U+0000 as U+FFFD.
		mine := nodesBefore(nodes, starts, len(nulAsReplacement(pair[:followerStart])))
		alone, _, _, err := readBlockAtItsPlace(follower, false, blockStandIns(follower, keys))
		if err != nil || readDifference(blocksAlone(alone), blocksAlone(nodes[len(mine):]), skip{}) != "" {
			return true
		}
		nodes = mine
	}
	return readDifference(blockAlone(block), blocksAlone(nodes), skip{}) != ""
}

// flagFromTheWholeParse flags the blocks of written, a document whose first block opens front
// matter its own bytes leave open, from the whole parse of markdown, its rendering: which blocks
// lie inside that front matter, and so which definitions stand, can change through any later
// block's line, so no block reads as its own bytes alone. Each block the writer rule marks is
// flagged where it is a front-matter node, where the whole parse is refused, or where the nodes
// that parse groups under it (renderingGroups) do not read back as it was written. It answers the
// labels the whole parse defines, as their source bytes spell them, or, where it is refused, the
// labels goldmark's reading of the source finds.
func (l *Layout) flagFromTheWholeParse(written *Node, markdown string) []string {
	groups, labels, err := renderingGroups(markdown, l)
	if err != nil {
		labels = renderingSourceLabels(markdown)
	}
	for index, block := range written.Children {
		if VerbatimTextCause(block, index == 0) == "" {
			continue
		}
		if block.Type == "frontmatter" || err != nil || readDifference(blockAlone(block), blocksAlone(groups[index]), skip{}) != "" {
			l.flags[index] |= blockVerbatimText
		}
	}
	return labels
}

// opensFrontMatterItLeavesOpen reports whether first, the first block of the document markdown is
// the rendering of, opens front matter that its own bytes do not close: a front-matter node the
// parser does not read whole as closed front matter, or a rule the renderer wrote `---`, which it
// writes `***` wherever that opener would be misread (renderBlocks). Front matter opens on a
// document's first line alone, so no later block opens any.
func opensFrontMatterItLeavesOpen(first *Node, markdown []byte) bool {
	switch first.Type {
	case "frontmatter":
		return !closedFrontMatter(first)
	case "hr":
		return len(markdown) >= 3 && string(markdown[:3]) == "---"
	}
	return false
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
	doc, err := parseMarkdown(blockReader, source+standIns, fromStart, first, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int) {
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
