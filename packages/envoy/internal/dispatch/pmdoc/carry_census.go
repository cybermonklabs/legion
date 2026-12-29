package pmdoc

import "slices"

// recordCarryUnit records the unit of top-level block index off its own writing: r has just
// written block with its carry recording on, and own is the bytes it wrote for that block.
func (l *Layout) recordCarryUnit(index int, block *Node, r *renderer, own string) {
	if unit := carryUnitOf(index, block, r, own); unit != nil {
		*l.census = append(*l.census, blockCarryUnit{block: int32(index), unit: unit})
	}
}

func censusUnit(units []blockCarryUnit, index int) *carryUnit {
	at, found := slices.BinarySearchFunc(units, int32(index), func(held blockCarryUnit, index int32) int { return int(held.block - index) })
	if !found {
		return nil
	}
	return units[at].unit
}

func (l *Layout) carryWholeCause() string {
	switch l.wholeCause {
	case causeBlankEmptyCode, causeSpansPastTheBudget:
		return l.wholeCause
	default:
		return ""
	}
}
