package pmdoc

import "slices"

// alignGenOrigins is the block of live each block of tree comes from, tree a copy of live
// (cloneNode) before any edit: the edits move and change these blocks and keep them, and a
// block an edit adds, a copy included, comes from none.
func alignGenOrigins(live, tree *Node) map[*Node]*Node {
	origins := map[*Node]*Node{}
	var read func(from, to *Node)
	read = func(from, to *Node) {
		fromKids, toKids := blockChildren(from), blockChildren(to)
		for index, block := range toKids {
			origins[block] = fromKids[index]
			read(fromKids[index], block)
		}
	}
	read(live, tree)
	return origins
}

// alignGenSources is the block of ref's live tree that each uploaded block comes from by the
// edits: the uploaded block at a path is the block of tree, the edited tree it was rendered from,
// at that path, and its origin's place in live is its place in ref's copy of live. It answers
// false, and no sources, where the upload parses to other blocks than tree holds.
func alignGenSources(ref *alignRef, live, tree *Node, origins map[*Node]*Node) (map[*Node]*Node, bool) {
	treeAt := map[string]*Node{}
	for block, path := range blockPaths(tree) {
		treeAt[path] = block
	}
	if len(treeAt) != len(ref.nextBlocks) {
		return nil, false
	}
	comparedAt := map[string]*Node{}
	for _, held := range ref.liveBlocks {
		comparedAt[ref.path[held]] = held
	}
	livePaths := blockPaths(live)
	sources := map[*Node]*Node{}
	for _, uploaded := range ref.nextBlocks {
		edited := treeAt[ref.path[uploaded]]
		if edited == nil || edited.Type != uploaded.Type {
			return nil, false
		}
		if origin := origins[edited]; origin != nil {
			sources[uploaded] = comparedAt[livePaths[origin]]
		}
	}
	return sources, true
}

// heldToTheEdits holds the stand-ins of one upload at one budget to the edits' ground truth,
// sources, the live block each uploaded block comes from (alignGenSources), and reads nothing of
// how the pairs were made: each stand-in may stand in (right), and an unchanged block of a
// content unique in both texts that comes from itself stands in, so a rule that refuses too much
// fails too. Every content it compares is as an upload can write it (sameWritten), but for the
// floor, which reads only blocks the upload leaves unchanged by key: the pairs come from keys, so
// a block holding a value no markdown writes is changed for them.
func (c alignGenCheck) heldToTheEdits(ref *alignRef, got *blockAlignment, sources map[*Node]*Node, fail func(check, format string, args ...any)) {
	describe := func(block *Node) string { return alignGenDescribe(ref, block) }
	describePair := func(paired alignedPair, held bool) string { return alignGenDescribePair(ref, paired, held) }
	occurs := func(blocks []*Node, block *Node) int {
		count := 0
		for _, other := range blocks {
			if ref.sameWritten(other, block) {
				count++
			}
		}
		return count
	}
	uniqueInBoth := func(block *Node) bool {
		return occurs(ref.liveBlocks, block) == 1 && occurs(ref.nextBlocks, block) == 1
	}
	describeSource := func(uploaded *Node) string {
		if source := sources[uploaded]; source != nil {
			return "live " + describe(source)
		}
		return "no live block (a copy or a new block)"
	}
	survives := func(held *Node) bool {
		return slices.ContainsFunc(ref.nextBlocks, func(uploaded *Node) bool { return sources[uploaded] == held && ref.sameWritten(held, uploaded) })
	}
	// segments numbers the children of two parents by the run that holds them between landmarks:
	// the children of a content unique in both texts that keep their order (alignRefIncreasing),
	// which the text tells apart. A landmark is numbered -1.
	segments := func(liveParent, nextParent *Node) map[*Node]int {
		liveKids, nextKids := blockChildren(liveParent), blockChildren(nextParent)
		var places []alignRefPlace
		for at, kid := range liveKids {
			if !uniqueInBoth(kid) {
				continue
			}
			for to, other := range nextKids {
				if ref.sameWritten(kid, other) {
					places = append(places, alignRefPlace{next: to, live: at})
				}
			}
		}
		landmarks := alignRefIncreasing(places)
		number := map[*Node]int{}
		for side, kids := range [2][]*Node{liveKids, nextKids} {
			run, mark := 0, 0
			for at, kid := range kids {
				if mark < len(landmarks) && (side == 0 && landmarks[mark].live == at || side == 1 && landmarks[mark].next == at) {
					mark, run = mark+1, run+1
					number[kid] = -1
					continue
				}
				number[kid] = run
			}
		}
		return number
	}
	// rank is block's place among the blocks of its content in its run, and how many those are.
	rank := func(block *Node, number map[*Node]int) (at, of int) {
		for _, kid := range blockChildren(ref.parent[block]) {
			if kid == block {
				at = of
			}
			if number[kid] == number[block] && ref.sameWritten(kid, block) {
				of++
			}
		}
		return at, of
	}
	// right reports whether uploaded may stand in for held. It may where it comes from held,
	// unchanged, moved or edited. Where the edits' history and the text part, the text decides,
	// since the upload holds only the text, and the text tells blocks apart by their content and by
	// the landmarks around them (segments): uploaded may stand in where it holds held's content,
	// unique in both texts, a block moved without change; where it holds held's content
	// at the same rank among as many blocks of that content in the same run, under a parent that
	// may stand in for held's parent, or both under the roots; where it comes from a live block of
	// held's content, under held's parent or the live block its own parent comes from, in held's
	// run, where held's content occurs once, so the text reads it as held edited in place; and where
	// it is new text that no live block holds while held survives nowhere unchanged, which the text
	// cannot tell from held edited in place.
	var right func(held, uploaded *Node) bool
	right = func(held, uploaded *Node) bool {
		source := sources[uploaded]
		if source == held || ref.sameWritten(held, uploaded) && uniqueInBoth(uploaded) {
			return true
		}
		if !ref.sameWritten(held, uploaded) && source == nil {
			return occurs(ref.liveBlocks, uploaded) == 0 && !survives(held)
		}
		liveParent, nextParent := ref.parent[held], ref.parent[uploaded]
		if liveParent == ref.liveRoot != (nextParent == ref.nextRoot) || liveParent != ref.liveRoot && !right(liveParent, nextParent) {
			return false
		}
		number := segments(liveParent, nextParent)
		if number[held] != number[uploaded] {
			return false
		}
		liveAt, liveOf := rank(held, number)
		if !ref.sameWritten(held, uploaded) {
			sourceParent := ref.parent[source]
			return ref.sameWritten(source, held) && liveOf == 1 &&
				(sourceParent == liveParent || nextParent != ref.nextRoot && sourceParent == sources[nextParent])
		}
		nextAt, nextOf := rank(uploaded, number)
		return liveAt == nextAt && liveOf == nextOf
	}
	for _, held := range ref.liveBlocks {
		paired, ok := got.pairs[held]
		if !ok || !paired.standsIn {
			continue
		}
		c.tally["stand-ins held to the edits' ground truth"]++
		if !right(held, paired.next) {
			fail("stand-in safety", "live %s stands in as %s, which comes from %s", describe(held), describePair(paired, true), describeSource(paired.next))
			break
		}
	}
	for _, uploaded := range ref.nextBlocks {
		held := sources[uploaded]
		if held == nil || !ref.sameKey(held, uploaded) || !uniqueInBoth(uploaded) {
			continue
		}
		if paired, ok := got.pairs[held]; !ok || paired.next != uploaded || !paired.standsIn {
			fail("stand-in liveness", "live %s comes through unchanged as %s, unique in both texts, and pairs as %s",
				describe(held), describe(uploaded), describePair(paired, ok))
			break
		}
	}
}
