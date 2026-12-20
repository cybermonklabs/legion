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
	changed, rendered, halted := true, true, false
	for changed && !halted {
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
			if halted = b.halted(); halted {
				break
			}
			moved, current, err := b.restoreTogether(r, at, moves)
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

// halted reports whether the restore may read no more: the work bound stopped its budget, which
// cuts the block short, or its budget reads nothing back. Each move the restore has taken read
// back, so the block halts where it last read back.
func (b *blockSpeller) halted() bool {
	if b.budget.over() {
		b.cut = true
		return true
	}
	return b.budget.isUnread()
}

// restoreTogether takes back each move of a batch that reads back. Where a reading of the block
// misreads only inside textblocks and keeps its blocks in their places (local), each textblock reads
// as its own lines do, so the moves of the textblocks that read back stay, and the moves of the
// misread textblocks are halved together, one reading for all of them at each step. A last reading
// confirms what was taken; a reading that is not local, or a confirmation that misreads, puts the
// batch back and leaves it to halveBatch. A restore that halts before a confirmation puts the batch
// back.
func (b *blockSpeller) restoreTogether(r *renderer, at blockPlace, moves []restoreMove) (bool, bool, error) {
	taken, current, local, err := b.takeLocal(r, at, textblockGroups(moves))
	if err != nil {
		return false, false, err
	}
	if local && (!taken || current) {
		return taken, current, nil
	}
	if b.halted() {
		for _, move := range moves {
			move.node.at = move.before
		}
		return false, false, nil
	}
	if local {
		verdict, err := b.reread(r, at)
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
	return b.halveBatch(r, at, moves)
}

// textblockGroups is moves grouped by the textblock each node stands in, in their order.
func textblockGroups(moves []restoreMove) [][]restoreMove {
	var groups [][]restoreMove
	at := map[string]int{}
	for _, move := range moves {
		key := pathKey(move.node.path)
		index, ok := at[key]
		if !ok {
			index = len(groups)
			at[key] = index
			groups = append(groups, nil)
		}
		groups[index] = append(groups[index], move)
	}
	return groups
}

// takeLocal reads groups' moves together, the block's other nodes where they stand, and keeps the
// groups whose textblock reads back. Each misread group goes back to where it stood and, holding
// more than one move, is split, and the first halves are taken together, then the second halves with
// what that took. A set of rungs already read (misreads) is not read again. It reports whether it
// took a move, whether its last reading was of the rungs it leaves and read back (current), and
// false for local where a reading was not local, after which its caller puts the moves back.
func (b *blockSpeller) takeLocal(r *renderer, at blockPlace, groups [][]restoreMove) (taken, current, local bool, err error) {
	if len(groups) == 0 || b.halted() {
		return false, false, true, nil
	}
	for _, group := range groups {
		for _, move := range group {
			move.node.at = move.next
		}
	}
	key := b.rungsKey()
	misread, known := b.misreads[key]
	if !known {
		verdict, err := b.reread(r, at)
		if err != nil || verdict.readsBack {
			return verdict.readsBack, verdict.readsBack, true, err
		}
		misread = b.misreads[key]
	}
	if misread == nil {
		return false, false, false, nil
	}
	var firsts, seconds [][]restoreMove
	covered := 0
	for _, group := range groups {
		if !misread[pathKey(group[0].node.path)] {
			taken = true
			continue
		}
		covered++
		for _, move := range group {
			move.node.at = move.before
		}
		if len(group) > 1 {
			middle := len(group) / 2
			firsts, seconds = append(firsts, group[:middle]), append(seconds, group[middle:])
		}
	}
	// A misread textblock that holds none of these moves read otherwise for another one's move.
	if covered != len(misread) {
		return false, false, false, nil
	}
	for _, halves := range [][][]restoreMove{firsts, seconds} {
		if len(halves) == 0 {
			continue
		}
		took, read, local, err := b.takeLocal(r, at, halves)
		if err != nil || !local {
			return false, false, local, err
		}
		taken, current = taken || took, read
	}
	return taken, current, true, nil
}

// localMisreads is the path of each textblock a reading misreads, by pathKey, where the reading is
// local: it runs past none of the block's bytes, reads one block that holds the written block's
// blocks in their places (sameBlocks), and misreads only inside textblocks; nil where it is not.
func (b *blockSpeller) localMisreads(verdict blockVerdict) map[string]bool {
	if verdict.crossing || verdict.refused || len(verdict.parsed) != 1 || !sameBlocks(b.want, verdict.parsed[0]) {
		return nil
	}
	misread := make(map[string]bool, len(verdict.misread))
	for _, m := range verdict.misread {
		if m.got == nil || !isTextblock(nodeAtPath(b.want, m.path).Type) {
			return nil
		}
		misread[pathKey(m.path)] = true
	}
	return misread
}

// sameBlocks reports whether got holds want's blocks in their places: the same containers, each
// with as many children as its markdown writes (writtenChildren), down to want's textblocks, which
// may read as any one block.
func sameBlocks(want, got *Node) bool {
	if isTextblock(want.Type) {
		return true
	}
	written := writtenChildren(want)
	if want.Type != got.Type || len(written) != len(got.Children) {
		return false
	}
	for index, child := range written {
		if !sameBlocks(child, got.Children[index]) {
			return false
		}
	}
	return true
}

// reread writes the block at its rungs again in place of its last writing and reads it back.
func (b *blockSpeller) reread(r *renderer, at blockPlace) (blockVerdict, error) {
	b.build()
	r.reset(at.start)
	b.writeAt(r, at.index)
	if r.err != nil {
		return blockVerdict{}, r.err
	}
	return b.readAt(r, at, false)
}

// halveBatch reads moves together and takes them where the block reads back; otherwise it puts
// them back and, holding more than one, takes each half in turn.
func (b *blockSpeller) halveBatch(r *renderer, at blockPlace, moves []restoreMove) (bool, bool, error) {
	if b.halted() {
		return false, false, nil
	}
	for _, move := range moves {
		move.node.at = move.next
	}
	if _, misread := b.misreads[b.rungsKey()]; !misread {
		verdict, err := b.reread(r, at)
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
	left, _, err := b.halveBatch(r, at, moves[:middle])
	if err != nil {
		return false, false, err
	}
	right, rendered, err := b.halveBatch(r, at, moves[middle:])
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
