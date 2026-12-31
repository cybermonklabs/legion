package pmdoc

import (
	"bytes"
	"fmt"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// NarrowedVerbatimBlocks returns the blocks whose verbatim bytes do not read back in context.
func NarrowedVerbatimBlocks(tree *Node) (blocks []int, folded bool, err error) {
	_, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		return nil, false, err
	}
	for index, flags := range layout.flags {
		if flags&blockReadsOtherwise != 0 {
			blocks = append(blocks, index)
		}
	}
	return blocks, layout.folded, nil
}

// NarrowedMarkdownBlocks diagnoses a stored rendering without changing its stored verdict.
func NarrowedMarkdownBlocks(markdown string) (blocks []int, folded bool, err error) {
	var starts []int
	var labels []string
	tree, err := parseMarkdown(blockReader, markdown, fromStart, dropLeadingMark, true, "", readBackBudget(), func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), offsets)
		labels = sourceFootnoteLabels(root)
	})
	if err != nil {
		return nil, foldedLabels(sourceLabelsAt(markdown, true)), err
	}
	ensureBlockIDs(tree, MintBlockID)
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
		if !held || !SameRendering(stored, rendering[layout.start(index):int(layout.ends[index])]) {
			blocks = append(blocks, index)
		}
	}
	return blocks, folded, nil
}

func (l *Layout) followerOf(index int) int {
	for next := index + 1; next < len(l.ends); next++ {
		if int(l.ends[next]) > l.start(next) {
			return next
		}
	}
	return -1
}

func (l *Layout) declinesAt(block *Node, markdown []byte, index int, keys FootnoteLabelKeys) bool {
	if block.Type == "frontmatter" {
		return true
	}
	start, follower := l.start(index), l.followerOf(index)
	if follower < 0 {
		return pairDeclines(block, string(markdown[start:l.ends[index]]), 0, index == 0, keys)
	}
	return pairDeclines(block, string(markdown[start:l.ends[follower]]), l.start(follower)-start, index == 0, keys)
}

func pairDeclines(block *Node, pair string, followerStart int, first bool, keys FootnoteLabelKeys) bool {
	nodes, starts, _, err := readBlockAtItsPlace(pair, first, blockStandIns(pair, keys))
	if err != nil {
		return true
	}
	if followerStart > 0 {
		follower := pair[followerStart:]
		mine := nodesBefore(nodes, starts, len(nulAsReplacement(pair[:followerStart])))
		alone, _, _, err := readBlockAtItsPlace(follower, false, blockStandIns(follower, keys))
		if err != nil || readDifference(blocksAlone(alone), blocksAlone(nodes[len(mine):]), skip{}) != "" {
			return true
		}
		nodes = mine
	}
	return readDifference(blocksAlone([]*Node{block}), blocksAlone(nodes), skip{}) != ""
}

func blocksAlone(blocks []*Node) *Node {
	return &Node{Type: "doc", Children: blocks}
}

func readBlockAtItsPlace(markdown string, first bool, standIns string) ([]*Node, []int, []string, error) {
	nodes, starts, labels, _, err := readBlockAtItsPlaceBudget(markdown, first, standIns, readBackBudget())
	return nodes, starts, labels, err
}

func readBlockAtItsPlaceBudget(markdown string, first bool, standIns string, budget *WriteBudget) ([]*Node, []int, []string, bool, error) {
	if markdown == "" {
		return nil, nil, nil, true, nil
	}
	source := nulAsReplacement(markdown)
	leading := keepLeadingMark
	unmarked := source
	rest := 0
	if first {
		leading = dropLeadingMark
		unmarked, _ = text.WithoutLeadingMark(source)
		_, rest, _ = parseFrontmatterBlock([]byte(unmarked + standIns))
	}
	full := source
	if standIns != "" && len(unmarked) > rest {
		full += standIns
		budget.elements.standIn = len(unmarked) - rest
	}
	var starts []int
	var labels []string
	noBlock := false
	doc, err := parseMarkdown(blockReader, full, fromStart, leading, first, "", budget, func(doc *Node, root ast.Node, _ []byte, rest int, offsets markdownOffsets) {
		starts = startsInMarkdown(sourceStarts(doc, root, rest), offsets)
		noBlock = root.FirstChild() == nil && rest == 0
		if standIns == "" {
			labels = sourceFootnoteLabels(root)
		}
	})
	if err != nil {
		return nil, nil, nil, false, err
	}
	nodes := nodesBefore(doc.Children, starts, len(source))
	return nodes, starts[:len(nodes)], labels, noBlock, nil
}

func nodesBefore(nodes []*Node, starts []int, boundary int) []*Node {
	for index, start := range starts {
		if start >= boundary {
			return nodes[:index]
		}
	}
	return nodes
}

func (l *Layout) flaggedCause() string {
	var held blockFlags
	for _, flags := range l.flags {
		held |= flags
	}
	switch {
	case held&blockVerbatimText != 0:
		return verbatimTextCause
	case held&blockMarkTwice != 0:
		return markTwiceCause
	}
	return ""
}

func (l *Layout) recordStructure(written *Node, markdown []byte, escaped footnoteLabelSet) {
	wholeFront := opensFrontMatterItLeavesOpen(written.Children[0], markdown)
	for index, block := range written.Children {
		if l.flags[index]&blockHoldsFootnoteDefinition != 0 {
			if labels := FootnoteDefinitionLabels(block); len(labels) > 0 {
				l.labels = append(l.labels, blockLabels{block: int32(index), labels: labels})
			}
		}
		own := markdown[l.start(index):l.ends[index]]
		if !wholeFront && bytes.Contains(own, []byte("[^")) {
			if labels := sourceLabelsAt(string(own), index == 0); len(labels) > 0 {
				l.sources = append(l.sources, blockLabels{block: int32(index), labels: labels})
			}
		}
	}
	sources := l.SourceLabels()
	if wholeFront {
		sources = l.flagFromTheWholeParse(written, string(markdown))
	}
	l.folded = foldedLabels(sources)
	l.footnotes = layoutFootnotes{set: escaped, keys: keyFootnoteSources(sources)}
	for index, block := range written.Children {
		cause := VerbatimTextCause(block, index == 0)
		if wholeFront || cause == "" {
			continue
		}
		if block.Type != "frontmatter" {
			l.marked = append(l.marked, int32(index))
		}
		if l.declinesAt(block, markdown, index, l.footnotes.keys) {
			l.flags[index] |= flagOfCause(cause)
		}
	}
	l.incremental = l.incremental && !wholeFront && !l.folded
	if wholeFront && l.wholeCause == "" {
		l.wholeCause = verbatimTextCause
	}
	if l.folded && l.wholeCause == "" {
		l.wholeCause = causeLabelChanged
	}
}

func (l *Layout) flagFromTheWholeParse(written *Node, markdown string) []string {
	groups, labels, err := renderingGroups(markdown, l)
	if err != nil {
		labels = sourceLabelsAt(markdown, true)
	}
	for index, block := range written.Children {
		cause := VerbatimTextCause(block, index == 0)
		if cause == "" {
			continue
		}
		if block.Type == "frontmatter" || err != nil || readDifference(blocksAlone([]*Node{block}), blocksAlone(groups[index]), skip{}) != "" {
			l.flags[index] |= flagOfCause(cause)
		}
	}
	return labels
}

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

func opensFrontMatterItLeavesOpen(first *Node, markdown []byte) bool {
	switch first.Type {
	case "frontmatter":
		return !closedFrontMatter(first)
	case "hr":
		return len(markdown) >= 3 && string(markdown[:3]) == "---"
	}
	return false
}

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

func startOfLine(markdown string, position int) int {
	for position > 0 && markdown[position-1] != '\n' {
		position--
	}
	return position
}
