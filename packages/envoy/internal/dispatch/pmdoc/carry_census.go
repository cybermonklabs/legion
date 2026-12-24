package pmdoc

import "slices"

// The carry census. An approval carry reads the carry unit of every top-level block it reads
// something of (carryUnit): the blocks holding a typed block, whose writings a carry neutralises
// differently, and the plain blocks whose escapes, definitions, list markers, leading byte-order
// mark or rule spelling a carry's dropped blocks could change. A layout whose records are measured
// (MeasureBlocks) holds every unit among them. Every other layout a render makes holds them too:
// the render records each top-level block's unit off the writing it makes of that block
// (renderer.blocks, recordCarryUnit), as MeasureBlocks reads it off its own (readsItsBytes), and a
// splice keeps the units of the blocks it keeps and records those of the blocks it renders
// (splicer.carry, splicer.measure). So an edit's carry reads and renders no untouched block.

// recordCarryUnit records, in l's census, the carry unit of top-level block index, written as the
// render wrote it and source as the tree held it, read off r, which has just written it with its
// carry recording on (renderer.beginCarryBlock), own being the bytes it wrote for the block.
func (l *Layout) recordCarryUnit(index int, written, source *Node, r *renderer, own string) {
	if unit := carryUnitOf(index, written, source, r, own); unit != nil {
		*l.census = append(*l.census, blockCarryUnit{block: int32(index), unit: unit})
	}
}

// censusUnit is the unit units hold of top-level block index, ordered by block, and nil for a
// block they hold none of.
func censusUnit(units []blockCarryUnit, index int) *carryUnit {
	at, found := slices.BinarySearchFunc(units, int32(index), func(held blockCarryUnit, index int32) int { return int(held.block - index) })
	if !found {
		return nil
	}
	return units[at].unit
}
