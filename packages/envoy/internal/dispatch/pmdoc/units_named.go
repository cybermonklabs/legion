package pmdoc

import (
	"maps"
	"slices"
)

// BlocksNamed are the top-level blocks of d that hold a block with one of ids, in document order. It
// sets each id to the count of the blocks that have it.
func (d ValidDocument) BlocksNamed(ids map[string]int) []int {
	for id := range ids {
		ids[id] = 0
	}
	if len(ids) == 0 {
		return nil
	}
	reads := d.NodeReads()
	reads.idSearches++
	var named []int
	for index, block := range d.doc.Children {
		holds := false
		reads.eachBlockID(block, func(id string) {
			if _, asked := ids[id]; asked {
				ids[id]++
				holds = true
			}
		})
		if holds {
			named = append(named, index)
		}
	}
	return named
}

// BlocksToRepair are the top-level blocks of d that hold a block without an id, or one of several
// blocks with the same id, in document order.
func (d ValidDocument) BlocksToRepair() []int {
	holders, repaired := map[string]int{}, map[int]struct{}{}
	for index, block := range d.doc.Children {
		Walk(block, func(node *Node) bool {
			if isInlineNodeType(node.Type) {
				return true
			}
			id, stored := storedBlockID(node)
			if !stored {
				repaired[index] = struct{}{}
				return true
			}
			if holder, repeated := holders[id]; repeated {
				repaired[holder], repaired[index] = struct{}{}, struct{}{}
				return true
			}
			holders[id] = index
			return true
		})
	}
	return slices.Sorted(maps.Keys(repaired))
}

// WithNeighbours adds to blocks, top-level blocks of d, those that decide how an edit in their place is
// written and read back: on each side the nearest block that writes text, with the empty paragraphs
// between, and where that is a list above, every list in the row that it ends and the block above them,
// since lists in a row take their markers by turns. They come in document order.
func (d ValidDocument) WithNeighbours(blocks []int) []int {
	all, near := d.doc.Children, map[int]struct{}{}
	for _, at := range blocks {
		near[at] = struct{}{}
		for above := at - 1; above >= 0; above-- {
			_, known := near[above]
			near[above] = struct{}{}
			if known || writtenClass(all[above]) == 0 {
				break
			}
		}
		for below := at + 1; below < len(all); below++ {
			near[below] = struct{}{}
			if writtenClass(all[below]) != blockEmptyParagraph {
				break
			}
		}
	}
	return slices.Sorted(maps.Keys(near))
}

// BlocksHolding are the top-level blocks of d that words stand in, also across several blocks, with the
// white space made alike, in document order.
func (d ValidDocument) BlocksHolding(words string) []int {
	needle, _ := normalizedRanges(words)
	if len(needle) == 0 {
		return nil
	}
	parts := d.parts
	if parts == nil {
		parts = newBlockParts(d.doc.Children, nil)
	}
	var holding []int
	for _, span := range parts.holding(textNormalized, string(needle)).blocks {
		for index := span.first; index < span.end; index++ {
			holding = append(holding, index)
		}
	}
	return holding
}
