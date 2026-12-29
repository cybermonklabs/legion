package pmdoc

import "slices"

func (l *Layout) recordCarryUnit(index int, block, source *Node, r *renderer, own string) {
	if unit := carryUnitOf(index, block, source, r, own); unit != nil {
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

type censusSplice struct {
	old          []blockCarryUnit
	next         []blockCarryUnit
	held, shared bool
	at           int
}

func (l *Layout) spliceCensus(runs []BlockRun) censusSplice {
	if l.census == nil {
		return censusSplice{}
	}
	c := censusSplice{old: *l.census, held: true}
	c.shared = blocksKeepTheirIndexes(runs) && !runsChangeAUnit(runs, c.old)
	if !c.shared {
		c.next = make([]blockCarryUnit, 0, len(c.old))
	}
	return c
}

func runsChangeAUnit(runs []BlockRun, units []blockCarryUnit) bool {
	old := 0
	for _, run := range runs {
		if run.Edit == BlockChanged {
			at, _ := slices.BinarySearchFunc(units, int32(old), compareCarryBlock)
			if at < len(units) && int(units[at].block) < old+run.Blocks {
				return true
			}
		}
		if run.Edit != BlockInserted {
			old += run.Blocks
		}
	}
	return false
}

func compareCarryBlock(held blockCarryUnit, block int32) int { return int(held.block - block) }

func (c *censusSplice) unshare(before int) {
	if !c.shared {
		return
	}
	c.shared = false
	at, _ := slices.BinarySearchFunc(c.old, int32(before), compareCarryBlock)
	c.next = make([]blockCarryUnit, at, len(c.old)+1)
	copy(c.next, c.old[:at])
	c.at = at
}

func (c *censusSplice) keep(old, index int) {
	if !c.held || c.shared {
		return
	}
	for c.at < len(c.old) && int(c.old[c.at].block) < old {
		c.at++
	}
	if c.at < len(c.old) && int(c.old[c.at].block) == old {
		c.next = append(c.next, blockCarryUnit{block: int32(index), unit: c.old[c.at].unit})
		c.at++
	}
}

func (c *censusSplice) render(old, index int, unit *carryUnit) {
	if !c.held {
		return
	}
	if c.shared && (unit != nil || old >= 0 && censusUnit(c.old, old) != nil) {
		c.unshare(index)
	}
	if unit != nil && !c.shared {
		c.next = append(c.next, blockCarryUnit{block: int32(index), unit: unit})
	}
}

func (c *censusSplice) finish(old, next *Layout) {
	switch {
	case !c.held:
	case c.shared:
		next.census = old.census
	default:
		census := c.next
		next.census = &census
	}
}
