package pmdoc

import "slices"

// MisreadBlocks says in which ways, beside text written as it stands, a document holds a block that
// its own rendering does not give back: a block that reads as none or as several, a text that carries
// one mark type twice, and a block whose rendering the parser refuses. An empty paragraph beside
// other blocks is written as nothing, so it is none of them.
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
		misread.MarkTwice = misread.MarkTwice || slices.Contains(VerbatimTextWriters(block, index == 0), markTwiceCause)
	}
	return misread, nil
}
