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

// alignGenTruth is the edits' ground truth for one upload: ref's two trees, sources, the live block
// each uploaded block comes from (alignGenSources), and uploadedOf, the uploaded block each live
// block comes through as.
type alignGenTruth struct {
	ref                 *alignRef
	sources, uploadedOf map[*Node]*Node
}

func newAlignGenTruth(ref *alignRef, sources map[*Node]*Node) alignGenTruth {
	t := alignGenTruth{ref: ref, sources: sources, uploadedOf: map[*Node]*Node{}}
	for uploaded, held := range sources {
		if held != nil {
			t.uploadedOf[held] = uploaded
		}
	}
	return t
}

func (t alignGenTruth) occurs(blocks []*Node, block *Node) int {
	count := 0
	for _, other := range blocks {
		if t.ref.sameWritten(other, block) {
			count++
		}
	}
	return count
}

func (t alignGenTruth) uniqueInBoth(block *Node) bool {
	return t.occurs(t.ref.liveBlocks, block) == 1 && t.occurs(t.ref.nextBlocks, block) == 1
}

// survives reports whether held comes through with its content as an upload can write it.
func (t alignGenTruth) survives(held *Node) bool {
	uploaded := t.uploadedOf[held]
	return uploaded != nil && t.ref.sameWritten(held, uploaded)
}

// runs numbers the children of two parents by the run that holds them between landmarks: the
// children for which landmark answers true that keep their order (alignRefIncreasing), which the
// text tells apart. A landmark is numbered -1.
func (t alignGenTruth) runs(liveParent, nextParent *Node, landmark func(kid *Node, liveKids, nextKids []*Node) bool) map[*Node]int {
	liveKids, nextKids := blockChildren(liveParent), blockChildren(nextParent)
	var places []alignRefPlace
	for at, kid := range liveKids {
		if !landmark(kid, liveKids, nextKids) {
			continue
		}
		for to, other := range nextKids {
			if t.ref.sameWritten(kid, other) {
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

// segments is the runs between the children of a content unique in both whole texts.
func (t alignGenTruth) segments(liveParent, nextParent *Node) map[*Node]int {
	return t.runs(liveParent, nextParent, func(kid *Node, _, _ []*Node) bool { return t.uniqueInBoth(kid) })
}

// siblingRuns is the runs between the children of a content that occurs once among each parent's
// children: the neighbours the text pairs around a changed block, though their content may occur
// again deeper in the texts. It reads the content alone, never the code's pairs.
func (t alignGenTruth) siblingRuns(liveParent, nextParent *Node) map[*Node]int {
	return t.runs(liveParent, nextParent, func(kid *Node, liveKids, nextKids []*Node) bool {
		return t.occurs(liveKids, kid) == 1 && t.occurs(nextKids, kid) == 1
	})
}

// rank is block's place among the blocks of its content in its run, and how many those are.
func (t alignGenTruth) rank(block *Node, number map[*Node]int) (at, of int) {
	for _, kid := range blockChildren(t.ref.parent[block]) {
		if kid == block {
			at = of
		}
		if number[kid] == number[block] && t.ref.sameWritten(kid, block) {
			of++
		}
	}
	return at, of
}

// editedAlone reports whether uploaded holds new text that no live block holds while held survives
// nowhere unchanged, and, in one run of their parents' children (siblingRuns), uploaded is the only
// uploaded block of new text and held the only live block that survives nowhere unchanged.
func (t alignGenTruth) editedAlone(held, uploaded *Node) bool {
	if t.occurs(t.ref.liveBlocks, uploaded) != 0 || t.survives(held) {
		return false
	}
	liveParent, nextParent := t.ref.parent[held], t.ref.parent[uploaded]
	number := t.siblingRuns(liveParent, nextParent)
	if number[held] != number[uploaded] {
		return false
	}
	fresh, lost := 0, 0
	for _, kid := range blockChildren(nextParent) {
		if number[kid] == number[uploaded] && t.occurs(t.ref.liveBlocks, kid) == 0 {
			fresh++
		}
	}
	for _, kid := range blockChildren(liveParent) {
		if number[kid] == number[held] && !t.survives(kid) {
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
// run, where held's content occurs once, so the text reads it as held edited in place; and where,
// under a parent that may stand in for held's, it is the one new text of held's run between the
// children whose content occurs once among each parent's (siblingRuns) and held the one live
// block of that run that survives nowhere unchanged (editedAlone), whether it is new or comes from
// another live block, since the text cannot tell held edited in place from a new block or from
// two blocks swapped across a landmark and edited.
func (t alignGenTruth) right(held, uploaded *Node) bool {
	ref := t.ref
	source := t.sources[uploaded]
	if source == held || ref.sameWritten(held, uploaded) && t.uniqueInBoth(uploaded) {
		return true
	}
	liveParent, nextParent := ref.parent[held], ref.parent[uploaded]
	if liveParent == ref.liveRoot != (nextParent == ref.nextRoot) || liveParent != ref.liveRoot && !t.right(liveParent, nextParent) {
		return false
	}
	number := t.segments(liveParent, nextParent)
	sameRun := number[held] == number[uploaded]
	liveAt, liveOf := t.rank(held, number)
	if ref.sameWritten(held, uploaded) {
		nextAt, nextOf := t.rank(uploaded, number)
		return sameRun && liveAt == nextAt && liveOf == nextOf
	}
	if t.editedAlone(held, uploaded) {
		return true
	}
	if source == nil || !sameRun {
		return false
	}
	sourceParent := ref.parent[source]
	return ref.sameWritten(source, held) && liveOf == 1 &&
		(sourceParent == liveParent || nextParent != ref.nextRoot && sourceParent == t.sources[nextParent])
}

// positioned reports whether held comes through where the edits left it: under the block held's
// parent became, or both under the roots, in held's own run between the landmarks (segments), and
// with each sibling that comes through on the same side of it as before, since the text cannot
// tell which of two blocks that cross moved. Its content may differ.
func (t alignGenTruth) positioned(held *Node) bool {
	ref := t.ref
	uploaded := t.uploadedOf[held]
	if uploaded == nil {
		return false
	}
	liveParent, nextParent := ref.parent[held], ref.parent[uploaded]
	if liveParent == ref.liveRoot != (nextParent == ref.nextRoot) || liveParent != ref.liveRoot && t.sources[nextParent] != liveParent {
		return false
	}
	if number := t.segments(liveParent, nextParent); number[held] != number[uploaded] {
		return false
	}
	liveKids, nextKids := blockChildren(liveParent), blockChildren(nextParent)
	liveAt, nextAt := slices.Index(liveKids, held), slices.Index(nextKids, uploaded)
	for at, kid := range liveKids {
		if other := t.uploadedOf[kid]; kid != held && other != nil && ref.parent[other] == nextParent &&
			at < liveAt != (slices.Index(nextKids, other) < nextAt) {
			return false
		}
	}
	return true
}

// heldToTheEdits holds the stand-ins of one upload at one budget to the edits' ground truth
// (alignGenTruth), and reads nothing of how the pairs were made: each stand-in may stand in
// (right), and an unchanged block that comes from itself stands in where its content is unique in
// both texts, or where the edits left it as repeatedFloor says, so a rule that refuses too much
// fails too. Every content it compares is as an upload can write it (sameWritten), but for the
// floors, which read only blocks the upload leaves unchanged by key: the pairs come from keys, so
// a block holding a value no markdown writes is changed for them.
func (c alignGenCheck) heldToTheEdits(ref *alignRef, got *blockAlignment, sources map[*Node]*Node, fail func(check, format string, args ...any)) {
	t := newAlignGenTruth(ref, sources)
	describe := func(block *Node) string { return alignGenDescribe(ref, block) }
	describePair := func(paired alignedPair, held bool) string { return alignGenDescribePair(ref, paired, held) }
	describeSource := func(uploaded *Node) string {
		if source := sources[uploaded]; source != nil {
			return "live " + describe(source)
		}
		return "no live block (a copy or a new block)"
	}
	for _, held := range ref.liveBlocks {
		paired, ok := got.pairs[held]
		if !ok || !paired.standsIn {
			continue
		}
		c.tally["stand-ins held to the edits' ground truth"]++
		if !t.right(held, paired.next) {
			fail("stand-in safety", "live %s stands in as %s, which comes from %s", describe(held), describePair(paired, true), describeSource(paired.next))
			break
		}
	}
	for _, uploaded := range ref.nextBlocks {
		held := sources[uploaded]
		if held == nil || !ref.sameKey(held, uploaded) || !t.uniqueInBoth(uploaded) {
			continue
		}
		if paired, ok := got.pairs[held]; !ok || paired.next != uploaded || !paired.standsIn {
			fail("stand-in liveness", "live %s comes through unchanged as %s, unique in both texts, and pairs as %s",
				describe(held), describe(uploaded), describePair(paired, ok))
			break
		}
	}
	c.repeatedFloor(t, got, fail)
}

// repeatedFloor holds a block of a content that repeats to a stand-in with a partner of its
// content where the edits left the block and each of its ancestors unchanged and positioned, and
// every copy of the content of each of them, on both sides, unchanged and positioned with each of
// its containers positioned, whatever their content: the text tells the block apart as well as it
// did. The rule reads the copies and the ancestors of the block's place alone, so this asks no
// more of it. Past the budget a repeated block may take a fresh id, so this reads only an upload
// whose walks all fit it.
func (c alignGenCheck) repeatedFloor(t alignGenTruth, got *blockAlignment, fail func(check, format string, args ...any)) {
	if got.fellBack {
		return
	}
	ref := t.ref
	placed, through := map[*Node]bool{}, map[*Node]bool{}
	for held, uploaded := range t.uploadedOf {
		placed[held] = t.positioned(held)
		through[held] = placed[held] && ref.sameKey(held, uploaded)
	}
	// left reports whether every block of block's content, on both sides, came through unchanged
	// and positioned, and each of its containers positioned.
	left := func(block *Node) bool {
		for _, other := range ref.liveBlocks {
			if !ref.sameWritten(other, block) {
				continue
			}
			if !through[other] {
				return false
			}
			for container := ref.parent[other]; container != ref.liveRoot; container = ref.parent[container] {
				if !placed[container] {
					return false
				}
			}
		}
		for _, other := range ref.nextBlocks {
			if source := t.sources[other]; ref.sameWritten(other, block) && (source == nil || !through[source]) {
				return false
			}
		}
		return true
	}
	for _, held := range ref.liveBlocks {
		if t.uniqueInBoth(held) {
			continue
		}
		kept := left(held)
		for block := ref.parent[held]; kept && block != ref.liveRoot; block = ref.parent[block] {
			kept = left(block)
		}
		if !kept {
			continue
		}
		c.tally["repeated blocks left unchanged in place with their ancestors and every copy"]++
		if paired, ok := got.pairs[held]; !ok || !paired.standsIn || !ref.sameKey(held, paired.next) {
			fail("stand-in liveness of repeated content", "live %s comes through unchanged in its place as %s, with its ancestors and every copy of their content, and pairs as %s",
				alignGenDescribe(ref, held), alignGenDescribe(ref, t.uploadedOf[held]), alignGenDescribePair(ref, paired, ok))
			break
		}
	}
}
