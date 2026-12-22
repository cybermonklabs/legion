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

// runs numbers the children of two parents by the run that holds them between landmarks, a
// landmark numbered -1, and the other children of each group of landmarks that cross numbered
// below -1, a number of each group's own: the one definition of a place for the stand-in rule and
// every check (landmarkSpans), read by the reference's own slow subsequence with no budget. It
// reads the content alone, never the code's pairs.
func (t alignGenTruth) runs(liveParent, nextParent *Node) map[*Node]int {
	liveKids, nextKids := blockChildren(liveParent), blockChildren(nextParent)
	walk := func(next, live []*Node) ([]alignRefPlace, bool) {
		places, _, _ := alignRefSubsequence(next, live, t.ref.sameWritten)
		return places, true
	}
	spans := t.ref.landmarkSpans(liveKids, nextKids, walk, func(int) bool { return true })
	number := map[*Node]int{}
	for side, kids := range [2][]*Node{liveKids, nextKids} {
		at := 0
		for run, span := range spans {
			from, to := span.liveFrom, span.liveTo
			if side == 1 {
				from, to = span.nextFrom, span.nextTo
			}
			for ; at < from; at++ {
				number[kids[at]] = run
			}
			mark := -1
			if len(span.marks) > 1 {
				mark = -2 - run
			}
			for ; at <= to; at++ {
				number[kids[at]] = mark
			}
			for _, landmark := range span.marks {
				if side == 0 {
					number[kids[landmark.live]] = -1
				} else {
					number[kids[landmark.next]] = -1
				}
			}
		}
		for ; at < len(kids); at++ {
			number[kids[at]] = len(spans)
		}
	}
	return number
}

// grouped reports whether number, a run's number, is that of a group of landmarks that cross.
func grouped(number int) bool { return number < -1 }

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
// nowhere unchanged, and, in one run of their parents' children (runs), uploaded is the only
// uploaded block of new text and held the only live block that survives nowhere unchanged.
func (t alignGenTruth) editedAlone(held, uploaded *Node) bool {
	if t.occurs(t.ref.liveBlocks, uploaded) != 0 || t.survives(held) {
		return false
	}
	liveParent, nextParent := t.ref.parent[held], t.ref.parent[uploaded]
	number := t.runs(liveParent, nextParent)
	if number[held] != number[uploaded] || grouped(number[held]) {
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
// the landmarks around them (runs): uploaded may stand in where it holds held's content,
// unique in both texts, a block moved without change; where it holds held's content
// at the same rank among as many blocks of that content in the same run, under a parent that
// may stand in for held's parent, or both under the roots; where it comes from a live block of
// held's content, under held's parent or the live block its own parent comes from, in held's
// run, where held's content occurs once, so the text reads it as held edited in place; and where,
// under a parent that may stand in for held's, it is the one new text of held's run and held the
// one live block of that run that survives nowhere unchanged (editedAlone), whether it is new or
// comes from another live block, since the text cannot tell held edited in place from a new block
// or from two blocks swapped across a landmark and edited. A block of a group of landmarks that
// cross, other than a landmark, may stand in only where it comes from held, since the text cannot
// show either landmark stayed.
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
	number := t.runs(liveParent, nextParent)
	if grouped(number[held]) || grouped(number[uploaded]) {
		return false
	}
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
// parent became, or both under the roots, in held's own run between the landmarks (runs), which
// is no group of landmarks that cross, and with each sibling that comes through on the same side
// of it as before, since the text cannot tell which of two blocks that cross moved. Its content
// may differ.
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
	if number := t.runs(liveParent, nextParent); number[held] != number[uploaded] || grouped(number[held]) {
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

// place is block's place on each side, read from the edits: where block is a landmark among its
// parent's children (runs), block alone, and else the run of its parent's children that holds
// it, with every block below them.
func (t alignGenTruth) place(block *Node) (live, next []*Node) {
	ref := t.ref
	uploaded := t.uploadedOf[block]
	liveParent, nextParent := ref.parent[block], ref.parent[uploaded]
	number := t.runs(liveParent, nextParent)
	if number[block] == -1 {
		return alignGenBelow(block), alignGenBelow(uploaded)
	}
	for side, parent := range [2]*Node{liveParent, nextParent} {
		for _, kid := range blockChildren(parent) {
			if number[kid] == number[block] {
				if side == 0 {
					live = append(live, alignGenBelow(kid)...)
				} else {
					next = append(next, alignGenBelow(kid)...)
				}
			}
		}
	}
	return live, next
}

// alignGenBelow is block and every block below it, in document order.
func alignGenBelow(block *Node) []*Node {
	all := []*Node{block}
	for _, kid := range blockChildren(block) {
		all = append(all, alignGenBelow(kid)...)
	}
	return all
}

// repeatedFloor holds a block of a content that repeats to a stand-in with a partner of its
// content where the edits left the block unchanged and in its place, kept each of its ancestors
// in its place, whatever its content, and touched no copy of the block's content in its place or
// in any of its ancestors' places (place): no copy was deleted, inserted, moved or edited away,
// and each copy's containers in that place stayed in theirs. The text then tells the block apart
// as well as it did, through each container (told): an unchanged one whose own copies in its
// place stayed too, or a changed one where no other block of its run holds a copy of the block's
// content below it; else the text cannot tell which of the two the container is, so this asks
// nothing of the block. The rule stands in pairs, so
// this reads only a block that the pairing carries, with each of its ancestors, to the block it
// came through as: the pairing carries elsewhere a block whose copy holds a value no markdown
// writes, and a typed block whose markdown names an id no one live block holds takes no part in
// it. Past the budget a repeated block may take a fresh id, so this reads only an upload whose
// walks all fit it.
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
	// untouched reports whether every copy of held's content in block's place stayed: each live
	// copy came through unchanged and positioned, with each of its containers below block's parent
	// positioned, and each uploaded copy comes from a live copy of that place.
	untouched := func(held, block *Node) bool {
		live, next := t.place(block)
		parent := ref.parent[block]
		for _, other := range live {
			if !ref.sameWritten(other, held) {
				continue
			}
			if !through[other] {
				return false
			}
			for container := ref.parent[other]; container != parent; container = ref.parent[container] {
				if !placed[container] {
					return false
				}
			}
		}
		for _, other := range next {
			if source := t.sources[other]; ref.sameWritten(other, held) && (source == nil || !through[source] || !slices.Contains(live, source)) {
				return false
			}
		}
		return true
	}
	// told reports whether the text tells container apart from the other blocks of its run. An
	// unchanged one is told apart where every copy of its own content in its place stayed, since
	// the pairs come from keys and a copy holding a value no markdown writes is changed for them.
	// A changed one is told apart where no other block of its run holds a copy of held's content
	// below it, and where, as the blurred condition says, no other live block holds the
	// content of its uploaded block and every uploaded block of its live content pairs with a live
	// block of that content: else another block could be the one the upload holds there.
	told := func(held, container *Node) bool {
		uploaded := t.uploadedOf[container]
		if ref.sameKey(container, uploaded) {
			return untouched(container, container)
		}
		for _, other := range ref.liveBlocks {
			if other != container && ref.sameWritten(other, uploaded) {
				return false
			}
		}
		for _, other := range ref.nextBlocks {
			if !ref.sameWritten(other, container) {
				continue
			}
			partnered := false
			for source, paired := range got.pairs {
				partnered = partnered || paired.next == other && ref.sameWritten(source, other)
			}
			if !partnered {
				return false
			}
		}
		live, _ := t.place(container)
		own, siblings := alignGenBelow(container), blockChildren(ref.parent[container])
		for _, other := range live {
			if ref.sameWritten(other, held) && !slices.Contains(own, other) && !slices.Contains(siblings, other) {
				return false
			}
		}
		return true
	}
	// carried reports whether the pairing carries block to the block it came through as.
	carried := func(block *Node) bool {
		paired, ok := got.pairs[block]
		return ok && paired.next == t.uploadedOf[block]
	}
	for _, held := range ref.liveBlocks {
		if t.uniqueInBoth(held) || !through[held] {
			continue
		}
		stays := untouched(held, held)
		for block := ref.parent[held]; stays && block != ref.liveRoot; block = ref.parent[block] {
			stays = placed[block] && untouched(held, block) && told(held, block)
		}
		if !stays {
			continue
		}
		elsewhere := !carried(held)
		for block := ref.parent[held]; !elsewhere && block != ref.liveRoot; block = ref.parent[block] {
			elsewhere = !carried(block)
		}
		if elsewhere {
			c.tally["repeated blocks left in place that the pairing carries, or carries an ancestor of, elsewhere"]++
			continue
		}
		c.tally["repeated blocks left unchanged in place with their ancestors and every copy"]++
		if paired := got.pairs[held]; !paired.standsIn {
			fail("stand-in liveness of repeated content", "live %s comes through unchanged in its place as %s, with its ancestors in theirs and every copy of its content in their places, and pairs as %s",
				alignGenDescribe(ref, held), alignGenDescribe(ref, t.uploadedOf[held]), alignGenDescribePair(ref, paired, true))
			break
		}
	}
}
