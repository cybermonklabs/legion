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
// how the pairs were made: each stand-in may stand in (right), and an unchanged block that comes
// from itself stands in where its content is unique in both texts, or where the edits left it,
// its ancestors and every copy of its content untouched, so a rule that refuses too much fails
// too. Every content it compares is as an upload can write it (sameWritten), but for the floors,
// which read only blocks the upload leaves unchanged by key: the pairs come from keys, so a block
// holding a value no markdown writes is changed for them.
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
	// editedAlone reports whether, in one run of held's parent and uploaded's (number), uploaded
	// holds new text that no live block holds and is the only uploaded block that does, and held is
	// the only live block that survives nowhere unchanged.
	editedAlone := func(held, uploaded *Node, number map[*Node]int) bool {
		if occurs(ref.liveBlocks, uploaded) != 0 || survives(held) {
			return false
		}
		fresh, lost := 0, 0
		for _, kid := range blockChildren(ref.parent[uploaded]) {
			if number[kid] == number[uploaded] && occurs(ref.liveBlocks, kid) == 0 {
				fresh++
			}
		}
		for _, kid := range blockChildren(ref.parent[held]) {
			if number[kid] == number[held] && !survives(kid) {
				lost++
			}
		}
		return fresh == 1 && lost == 1
	}
	// right reports whether uploaded may stand in for held. It may where it comes from held,
	// unchanged, moved or edited. Where the edits' history and the text part, the text decides,
	// since the upload holds only the text, and the text tells blocks apart by their content and by
	// the landmarks around them (segments): uploaded may stand in where it holds held's content,
	// unique in both texts, a block moved without change; where it holds held's content
	// at the same rank among as many blocks of that content in the same run, under a parent that
	// may stand in for held's parent, or both under the roots; where it comes from a live block of
	// held's content, under held's parent or the live block its own parent comes from, in held's
	// run, where held's content occurs once, so the text reads it as held edited in place; where
	// it is new text that no live block holds while held survives nowhere unchanged, which the text
	// cannot tell from held edited in place; and where it comes from another live block but is the
	// one new text of held's run, under a parent that may stand in for held's, and held the one live
	// block of that run that survives nowhere unchanged (editedAlone), since the text cannot tell
	// two blocks edited in place from two swapped across a landmark and edited.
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
				(sourceParent == liveParent || nextParent != ref.nextRoot && sourceParent == sources[nextParent]) ||
				editedAlone(held, uploaded, number)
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
	// uploadedOf is the uploaded block of each live block an uploaded block comes from.
	uploadedOf := map[*Node]*Node{}
	for _, uploaded := range ref.nextBlocks {
		if held := sources[uploaded]; held != nil {
			uploadedOf[held] = uploaded
		}
	}
	// positioned reports whether uploaded comes from held where the edits left it: under the block
	// held's parent became, or both under the roots, in held's own run between the landmarks
	// (segments), and with each sibling that comes through on the same side of it as before, since
	// the text cannot tell which of two blocks that cross moved. Its content may differ.
	positioned := func(held, uploaded *Node) bool {
		if held == nil || sources[uploaded] != held {
			return false
		}
		liveParent, nextParent := ref.parent[held], ref.parent[uploaded]
		if liveParent == ref.liveRoot != (nextParent == ref.nextRoot) || liveParent != ref.liveRoot && sources[nextParent] != liveParent {
			return false
		}
		if number := segments(liveParent, nextParent); number[held] != number[uploaded] {
			return false
		}
		liveKids, nextKids := blockChildren(liveParent), blockChildren(nextParent)
		liveAt, nextAt := slices.Index(liveKids, held), slices.Index(nextKids, uploaded)
		for at, kid := range liveKids {
			if other := uploadedOf[kid]; kid != held && other != nil && ref.parent[other] == nextParent &&
				at < liveAt != (slices.Index(nextKids, other) < nextAt) {
				return false
			}
		}
		return true
	}
	// cameThrough is the uploaded block of each live block that is positioned and unchanged by key.
	cameThrough := map[*Node]*Node{}
	for held, uploaded := range uploadedOf {
		if positioned(held, uploaded) && ref.sameKey(held, uploaded) {
			cameThrough[held] = uploaded
		}
	}
	// whole reports whether held and each of its ancestors came through unchanged and positioned.
	whole := func(held *Node) bool {
		for block := held; block != ref.liveRoot; block = ref.parent[block] {
			if _, through := cameThrough[block]; !through {
				return false
			}
		}
		return true
	}
	// stays reports whether held came through unchanged and positioned, and each of its
	// ancestors positioned, whatever its content.
	stays := func(held *Node) bool {
		if _, through := cameThrough[held]; !through {
			return false
		}
		for block := ref.parent[held]; block != ref.liveRoot; block = ref.parent[block] {
			if !positioned(block, uploadedOf[block]) {
				return false
			}
		}
		return true
	}
	// A block of a content that repeats stands in with a partner of its content where the edits
	// left it and each of its ancestors unchanged in their places, and every copy of its content,
	// on both sides, unchanged in its place, whatever became of the copy's containers there: the
	// text tells the block apart as well as it did. The rule reads the copies and the ancestors of
	// the block's place alone, so this asks no more of it. Past the budget a repeated block may
	// take a fresh id, so this reads only an upload whose walks all fit it.
	for _, held := range ref.liveBlocks {
		if got.fellBack || uniqueInBoth(held) || !whole(held) {
			continue
		}
		left := true
		for _, other := range ref.liveBlocks {
			if left && ref.sameWritten(other, held) {
				left = stays(other)
			}
		}
		for _, other := range ref.nextBlocks {
			if left && ref.sameWritten(other, held) {
				source := sources[other]
				left = source != nil && cameThrough[source] == other && stays(source)
			}
		}
		if !left {
			continue
		}
		c.tally["repeated blocks left unchanged in place with every copy of their content"]++
		if paired, ok := got.pairs[held]; !ok || !paired.standsIn || !ref.sameKey(held, paired.next) {
			fail("stand-in liveness of repeated content", "live %s comes through unchanged in its place as %s, with its ancestors and every copy of its content, and pairs as %s",
				describe(held), describe(cameThrough[held]), describePair(paired, ok))
			break
		}
	}
}
