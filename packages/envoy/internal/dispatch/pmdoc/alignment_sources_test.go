//go:build testhooks

package pmdoc

import "slices"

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

func alignGenBelow(block *Node) []*Node {
	all := []*Node{block}
	for _, kid := range blockChildren(block) {
		all = append(all, alignGenBelow(kid)...)
	}
	return all
}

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
	told := func(held, container *Node) bool {
		uploaded := t.uploadedOf[container]
		if ref.sameKey(container, uploaded) {
			return untouched(container, container)
		}
		if container.Type != uploaded.Type || ref.named[uploaded] != "" || IsTypedBlock(container.Type) && ref.namedIDs[container.ID()] {
			return false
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
	pairedElsewhere := func(block *Node) bool {
		paired, ok := got.pairs[block]
		return ok && paired.next != t.uploadedOf[block]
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
		elsewhere := pairedElsewhere(held)
		for block := ref.parent[held]; !elsewhere && block != ref.liveRoot; block = ref.parent[block] {
			elsewhere = pairedElsewhere(block)
		}
		if elsewhere {
			c.tally["repeated blocks left in place that the pairing carries, or carries an ancestor of, elsewhere"]++
			continue
		}
		c.tally["repeated blocks left unchanged in place with their ancestors and every copy"]++
		if paired, ok := got.pairs[held]; !paired.standsIn {
			fail("stand-in liveness of repeated content", "live %s comes through unchanged in its place as %s, with its ancestors in theirs and every copy of its content in their places or edited in place, and pairs as %s",
				alignGenDescribe(ref, held), alignGenDescribe(ref, t.uploadedOf[held]), alignGenDescribePair(ref, paired, ok))
			break
		}
	}
}
