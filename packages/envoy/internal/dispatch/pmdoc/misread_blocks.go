package pmdoc

import "slices"

// MisreadBlocks says in which ways, beside text written as it stands, a document holds a block that
// its own rendering does not give back: a block that reads as none or as several, a text that carries
// one mark type twice, and a block whose rendering the parser refuses. An empty paragraph beside
// other blocks is none of them. A paragraph that holds a line break alone is written as nothing too,
// and it loses the line break, so it reads as none.
type MisreadBlocks struct {
	ReadsAsOthers, MarkTwice, Refused bool
}

// MisreadBlocksOf measures each block of tree's rendering as an edit's splice does.
func MisreadBlocksOf(tree *Node) (MisreadBlocks, error) {
	markdown, _, layout, err := RenderWithLayout(tree)
	if err != nil {
		return MisreadBlocks{}, err
	}
	if err := layout.MeasureBlocks(markdown, func(index int) (*Node, error) { return tree.Children[index], nil }); err != nil {
		return MisreadBlocks{}, err
	}
	totals := layout.measurements().totals
	misread := MisreadBlocks{ReadsAsOthers: totals.unaligned != 0, Refused: totals.refused != 0}
	for index, block := range tree.Children {
		misread.ReadsAsOthers = misread.ReadsAsOthers || layout.flags[index]&blockEmptyParagraph != 0 && len(block.Children) != 0
		misread.MarkTwice = misread.MarkTwice || slices.Contains(VerbatimTextWriters(block, index == 0), markTwiceCause)
	}
	return misread, nil
}
