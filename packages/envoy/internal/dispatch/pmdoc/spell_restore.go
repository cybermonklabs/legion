package pmdoc

import "slices"

type restoreMove struct {
	node         *ladderNode
	before, next int
}

func (b *blockSpeller) restore(r *renderer, at blockPlace) error {
	return b.restoreChecked(r, at, false)
}

func (b *blockSpeller) restoreRawTitles(r *renderer, at blockPlace) error {
	b.misreads = nil
	return b.restoreChecked(r, at, true)
}

func (b *blockSpeller) restoreChecked(r *renderer, at blockPlace, rawTitles bool) error {
	maxRungs := 0
	for _, n := range b.nodes {
		maxRungs = max(maxRungs, len(n.ladder))
	}
	moves := make([]restoreMove, 0, len(b.nodes))
	changed, rendered := true, true
	for changed {
		changed = false
		for next := range maxRungs {
			moves = moves[:0]
			for _, n := range b.nodes {
				if n.bound || next >= n.at || n.untried && n.ladder[next] < rungNearest {
					continue
				}
				title := n.kind == ladderLinkTitle || n.kind == ladderImageTitle
				if rawTitles {
					if !title || n.rung() != rungReferences || n.ladder[next] != rungAsWritten {
						continue
					}
				} else if n.faithful() && next < n.first {
					continue
				} else if title {
					// A stepped title keeps references unless the byte bound needs its raw spelling.
					if n.faithful() || n.ladder[next] == rungAsWritten && slices.Contains(n.ladder, rungReferences) {
						continue
					}
				}
				moves = append(moves, restoreMove{node: n, before: n.at, next: next})
			}
			if len(moves) == 0 {
				continue
			}
			moved, current, err := b.restoreBatch(r, at, moves)
			if err != nil {
				return err
			}
			changed, rendered = changed || moved, current
		}
	}
	if !rendered {
		b.build()
		r.reset(at.start)
		b.writeAt(r, at.index)
	}
	return r.err
}

func (b *blockSpeller) restoreBatch(r *renderer, at blockPlace, moves []restoreMove) (bool, bool, error) {
	for _, move := range moves {
		move.node.at = move.next
	}
	if !b.misreads[b.rungsKey()] {
		b.build()
		r.reset(at.start)
		b.writeAt(r, at.index)
		if r.err != nil {
			return false, false, r.err
		}
		verdict, err := b.readAt(r, at)
		if err != nil {
			return false, false, err
		}
		if verdict.readsBack {
			return true, true, nil
		}
	}
	for _, move := range moves {
		move.node.at = move.before
	}
	if len(moves) == 1 {
		return false, false, nil
	}
	// One failure can hide later failures, so each half is read with earlier accepted moves applied.
	middle := len(moves) / 2
	left, _, err := b.restoreBatch(r, at, moves[:middle])
	if err != nil {
		return false, false, err
	}
	right, rendered, err := b.restoreBatch(r, at, moves[middle:])
	return left || right, rendered, err
}

// rungs is where each of the block's nodes stands and whether the bound took it, which setRungs
// puts back.
func (b *blockSpeller) rungs() []nodeRung {
	rungs := make([]nodeRung, len(b.nodes))
	for index, n := range b.nodes {
		rungs[index] = nodeRung{n.at, n.bound}
	}
	return rungs
}

func (b *blockSpeller) setRungs(rungs []nodeRung) {
	for index, n := range b.nodes {
		n.at, n.bound = rungs[index].at, rungs[index].bound
	}
}
