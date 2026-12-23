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

// positioned reports whether held comes through where the edits left it: under the block held's
// parent became, or both under the roots, with each sibling that comes through on the same side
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
// (alignGenTruth) where the readings decided them, and reads nothing of how the pairs were made:
// an unchanged block that comes from itself stands in where its content is unique in both texts,
// or where the edits left it as repeatedFloor says, so a rule that refuses too much fails.
// Whether a stand-in may stand in is the readings' (oracleStands), read from the two texts alone.
// Every content it compares is as an upload can write it (sameWritten), but for the floors, which
// read only blocks the upload leaves unchanged by key: the pairs come from keys, so a block
// holding a value no markdown writes is changed for them.
func (c alignGenCheck) heldToTheEdits(ref *alignRef, got *alignedUpload, sources map[*Node]*Node, fail func(check, format string, args ...any)) {
	t := newAlignGenTruth(ref, sources)
	describe := func(block *Node) string { return alignGenDescribe(ref, block) }
	describePair := func(paired alignedPair, held bool) string { return alignGenDescribePair(ref, paired, held) }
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

// place is block's place on each side: its parent's children and the children of the block its
// parent became, with every block below them.
func (t alignGenTruth) place(block *Node) (live, next []*Node) {
	ref := t.ref
	for _, kid := range blockChildren(ref.parent[block]) {
		live = append(live, alignGenBelow(kid)...)
	}
	for _, kid := range blockChildren(ref.parent[t.uploadedOf[block]]) {
		next = append(next, alignGenBelow(kid)...)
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
// in its place, whatever its content, and left every other copy of the block's content, and of
// each unchanged ancestor's, in the block's place and in each ancestor's place (place) unchanged
// in its place. A copy deleted, inserted or moved across the block asks nothing of it, and nor does
// a copy edited in place: the free order lets a reading edit either copy and keep the other. Each
// copy's containers in that place stayed in theirs. The text then tells the block apart as well
// as it did, and it does so through each container (told): an unchanged one whose own copies in
// its place stayed too, or a changed one where no other block of its run holds a copy of the
// block's content below it, and that lies among no other changed container of its type in one run
// between unique blocks the edits kept in place, where the readings may match the two in either
// order (freeOrder); else the text cannot tell which of the two the container is, so this asks
// nothing of the block. A block that a unique block crossed is not in its place, so this asks
// nothing of a block moved past a unique one (`Q, U, - Q`
// uploaded as `U, Q, - Q`): the readings hold those where the oracle reads the texts
// (oracleStands), and the stand-in rows hold the rest. The rule stands in pairs, so this reads
// only a block that the pairing carries, with each of its ancestors, to the block it came through
// as: the pairing carries elsewhere a block whose copy holds a value no markdown writes, and a
// typed block whose markdown names an id no one live block holds takes no part in it. Past the
// budget a repeated block may take a fresh id, or keep its id with no stand-in where the moves path
// left its part's free orders unread (degraded), so this reads only an upload whose readings all
// fit it, and no block the readings left undecided.
func (c alignGenCheck) repeatedFloor(t alignGenTruth, got *alignedUpload, fail func(check, format string, args ...any)) {
	if got.fellBack || got.degraded > 0 {
		return
	}
	ref := t.ref
	placed, through := map[*Node]bool{}, map[*Node]bool{}
	for held, uploaded := range t.uploadedOf {
		placed[held] = t.positioned(held)
		through[held] = placed[held] && ref.sameKey(held, uploaded)
	}
	// untouched reports whether every other copy of held's content in block's place stayed: each
	// live copy came through unchanged, with each of its containers below block's parent
	// positioned, and each uploaded copy comes from such a live block of that place.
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
			if !ref.sameWritten(other, held) {
				continue
			}
			if source := t.sources[other]; source == nil || !slices.Contains(live, source) || !through[source] {
				return false
			}
		}
		return true
	}
	// told reports whether the text tells container apart from the other blocks of its run. An
	// unchanged one is told apart where every copy of its own content in its place stayed, since
	// the pairs come from keys and a copy holding a value no markdown writes is changed for them.
	// A changed one is told apart where no other block of its run holds a copy of held's content
	// below it, and where no other live block holds the content of its uploaded block and every
	// uploaded block of its live content pairs with a live block of that content: else another
	// block could be the one the upload holds there.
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
	// freeOrder reports whether container, changed, lies among two or more changed containers of
	// its type, in their places, in one run of its parent's children between unique blocks the
	// edits kept unchanged in place.
	freeOrder := func(container *Node) bool {
		if ref.sameWritten(container, t.uploadedOf[container]) {
			return false
		}
		count, inRun := 0, false
		for _, kid := range blockChildren(ref.parent[container]) {
			if t.uniqueInBoth(kid) && through[kid] {
				if inRun {
					break
				}
				count = 0
				continue
			}
			inRun = inRun || kid == container
			if uploaded := t.uploadedOf[kid]; kid.Type == container.Type && len(blockChildren(kid)) > 0 && placed[kid] && !ref.sameWritten(kid, uploaded) {
				count++
			}
		}
		return count > 1
	}
	// carried reports whether the pairing carries block to the block it came through as.
	carried := func(block *Node) bool {
		paired, ok := got.pairs[block]
		return ok && paired.next == t.uploadedOf[block]
	}
	for _, held := range ref.liveBlocks {
		if t.uniqueInBoth(held) || !through[held] || got.undecided[held] {
			continue
		}
		stays := untouched(held, held)
		for block := ref.parent[held]; stays && block != ref.liveRoot; block = ref.parent[block] {
			stays = placed[block] && untouched(held, block) && told(held, block) && !freeOrder(block)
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
			fail("stand-in liveness of repeated content", "live %s comes through unchanged in its place as %s, with its ancestors in theirs and every copy of its content in their places or edited in place, and pairs as %s",
				alignGenDescribe(ref, held), alignGenDescribe(ref, t.uploadedOf[held]), alignGenDescribePair(ref, paired, true))
			break
		}
	}
}
