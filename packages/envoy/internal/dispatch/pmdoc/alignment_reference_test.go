package pmdoc

import (
	"fmt"
	"slices"
)

// referenceKeysEqual reports whether a and b, two nodes of live or next, hold one content class:
// one type, text, attributes but for a block's id and a typed block's server state
// (unchangedContentAttrs), marks with their attributes, children of one class each in order, and
// at each typed node one id term. A typed node's id term is, in the upload, the id its markdown
// names, and in live its own id where some uploaded block names that id. That class is the key
// of every block not keyed id:X.
func referenceKeysEqual(live, next *Node, written map[string]string, a, b *Node) bool {
	return newAlignRef(live, next, written).sameClass(a, b)
}

// unchangedNode reports whether next, a block of an upload, leaves live as it is, but for the ids
// a block may be given and a typed block's server attributes (unchangedAttrs): the equality the
// content classes are held to. A text run equal node for node is equal as a normalized run, so
// the children need no normalizing to be compared.
func unchangedNode(next, live *Node) bool {
	return equalNode(next, live, unchangedAttrs)
}

// unchangedAttrs compares a block's attributes in next and live: an untyped block's but for its
// id; a typed block's whose markdown names an id, the one that markdown wrote and so part of what
// the block is, but for the server attributes an upload resets, the answer itself apart
// (attrsEqualOutsideServerState); and a typed block's that names no id as unchangedContentAttrs
// compares it, its id and the whole of its server state left out.
func unchangedAttrs(next, live *Node) bool {
	typ, typed := typedBlock(next.Type)
	if !typed {
		return attrsEqualButBlockID(next.Attrs, live.Attrs)
	}
	return attrsEqualButServerState(next.Attrs, live.Attrs, typ.Attributes, next.ID() == "")
}

// alignRef is the upload's alignment worked out the slow way, so alignUpload can be held to
// the same rules: every equality is a deep read of two subtrees, every count compares a block
// with every block, and every subsequence comes from an O(n·m) table, with the tie rules and the
// work budget alignUpload states. One alignRef reads two trees once (newAlignRef) and
// aligns them within any budget (align). Beside the pairs it records the anchors, gaps and
// sub-gaps it cut, which the generated test reads back to hold the code's pairs to the places
// they must keep.
type alignRef struct {
	liveRoot, nextRoot     *Node
	written                map[string]string
	liveBlocks, nextBlocks []*Node
	// path, parent and index place each block of both trees.
	path   map[*Node]string
	parent map[*Node]*Node
	index  map[*Node]int
	// term is each typed node's id term; named is the id each uploaded typed block's markdown
	// names, and namedIDs every id the upload names.
	term     map[*Node]string
	named    map[*Node]string
	namedIDs map[string]bool
	// idKey is X for each block keyed id:X, in both trees: an uploaded typed block naming X where
	// exactly one live block holds X, a typed block of its type, and no other uploaded block
	// names X, and that live block.
	idKey map[*Node]string
	// partner is the other block of each block's unique pair, in both directions.
	partner map[*Node]*Node

	pairs map[*Node]alignedPair
	taken map[*Node]bool
	queue []alignRefParents
	// left is what is left of the budget, and -1 once a walk passed it; charged is the charge of
	// the walks that ran within it, and fellBack whether some step took its fallback.
	left     int
	charged  int
	fellBack bool
	// anchor is each live block of an in-place anchor.
	anchor  map[*Node]bool
	gaps    []alignRefRun
	subGaps []alignRefRun
}

// alignRefParents is a pair of parents whose children are still to align.
type alignRefParents struct{ live, next *Node }

// alignRefRun is the live and the uploaded blocks of one gap or sub-gap, in order.
type alignRefRun struct{ live, next []*Node }

// alignRefPlace is a pair of blocks by their indexes in two runs.
type alignRefPlace struct{ next, live int }

// newAlignRef readies a run over live, the live document as the upload writes it
// (StripAnchorMarks), next, the upload as parsed before any id is given (parseUnstamped), and
// written, the id the upload's markdown names for each block, by path (writtenBlockIDs).
func newAlignRef(live, next *Node, written map[string]string) *alignRef {
	r := &alignRef{
		liveRoot: live, nextRoot: next, written: written,
		path: map[*Node]string{}, parent: map[*Node]*Node{}, index: map[*Node]int{},
		term: map[*Node]string{}, named: map[*Node]string{}, namedIDs: map[string]bool{},
		idKey: map[*Node]string{}, partner: map[*Node]*Node{},
	}
	namers := map[string]int{}
	holders := map[string][]*Node{}
	var read func(node *Node, path string, live bool)
	read = func(node *Node, path string, live bool) {
		for index, block := range blockChildren(node) {
			key := blockPathKey(path, index)
			r.path[block], r.parent[block], r.index[block] = key, node, index
			if live {
				r.liveBlocks = append(r.liveBlocks, block)
				if id, holds := storedBlockID(block); holds {
					holders[id] = append(holders[id], block)
				}
			} else {
				r.nextBlocks = append(r.nextBlocks, block)
				if id, names := written[key]; names && IsTypedBlock(block.Type) {
					r.named[block] = id
					r.namedIDs[id] = true
					namers[id]++
				}
			}
			read(block, key, live)
		}
	}
	read(live, "", true)
	read(next, "", false)

	alignRefWalk(next, func(node *Node) {
		if IsTypedBlock(node.Type) {
			r.term[node] = r.named[node]
		}
	})
	alignRefWalk(live, func(node *Node) {
		if IsTypedBlock(node.Type) && r.namedIDs[node.ID()] {
			r.term[node] = node.ID()
		}
	})
	for _, block := range r.nextBlocks {
		id, names := r.named[block]
		if !names {
			continue
		}
		if held := holders[id]; namers[id] == 1 && len(held) == 1 && held[0].Type == block.Type {
			r.idKey[block], r.idKey[held[0]] = id, id
		}
	}

	for _, uploaded := range r.nextBlocks {
		var match *Node
		liveCount, nextCount := 0, 0
		for _, held := range r.liveBlocks {
			if r.sameKey(held, uploaded) {
				match = held
				liveCount++
			}
		}
		for _, other := range r.nextBlocks {
			if r.sameKey(other, uploaded) {
				nextCount++
			}
		}
		if liveCount == 1 && nextCount == 1 {
			r.partner[uploaded], r.partner[match] = match, uploaded
		}
	}
	return r
}

// alignRefWalk calls visit on node and every node under it, inline nodes included.
func alignRefWalk(node *Node, visit func(*Node)) {
	visit(node)
	for _, child := range node.Children {
		alignRefWalk(child, visit)
	}
}

// sameClass is the deep form of the content class: the whole of both subtrees is read.
func (r *alignRef) sameClass(a, b *Node) bool {
	return equalNode(a, b, func(x, y *Node) bool {
		return r.term[x] == r.term[y] && unchangedContentAttrs(x, y)
	})
}

// sameKey reports whether two blocks share a key: one written id X for two blocks keyed id:X, or
// one content class for two blocks keyed by their content.
func (r *alignRef) sameKey(a, b *Node) bool {
	idA, keyedA := r.idKey[a]
	idB, keyedB := r.idKey[b]
	if keyedA || keyedB {
		return keyedA && keyedB && idA == idB
	}
	return r.sameClass(a, b)
}

// align aligns the two trees within budget, the work the subsequence walks may take, and answers
// the pairs, keyed by the live block. A pair below the roots stands in only where the pair of
// its two parents stands in, but a pair of a key unique in both whole trees, which may stand
// under other parents: the reference takes that rule as a pass over the pairs once they are all
// made, in document order, so each parent's answer is final before its children's.
func (r *alignRef) align(budget int) map[*Node]alignedPair {
	r.pairs, r.taken, r.queue = map[*Node]alignedPair{}, map[*Node]bool{}, nil
	r.left, r.charged, r.fellBack = budget, 0, false
	r.anchor, r.gaps, r.subGaps = map[*Node]bool{}, nil, nil
	for _, uploaded := range r.nextBlocks {
		if held := r.partner[uploaded]; held != nil {
			r.pair(held, alignedPair{next: uploaded, kind: pairUnique, standsIn: true, carries: true})
		}
	}
	r.queue = append(r.queue, alignRefParents{live: r.liveRoot, next: r.nextRoot})
	for len(r.queue) > 0 {
		parents := r.queue[0]
		r.queue = r.queue[1:]
		r.alignChildren(parents.live, parents.next)
	}
	for _, held := range r.liveBlocks {
		paired, ok := r.pairs[held]
		if !ok || !paired.standsIn || paired.kind == pairUnique {
			continue
		}
		liveParent, nextParent := r.parent[held], r.parent[paired.next]
		if liveParent == r.liveRoot && nextParent == r.nextRoot {
			continue
		}
		if above, stood := r.pairs[liveParent]; stood && above.standsIn && above.next == nextParent {
			continue
		}
		paired.standsIn = false
		r.pairs[held] = paired
	}
	return r.pairs
}

// walk is one subsequence walk (alignRefSubsequence) charged to the budget: (d+1)² +
// (2d+1)·min(n', m') for n' and m' blocks whose key the other run holds and d = n'+m'-2L, the
// cells and snake steps Myers' greedy layers take for that distance. walked is false where the
// charge passes what is left: the step takes its fallback, and so does every later walk. Where a
// run holds nothing to pair, no walk runs, and nothing is charged or falls back.
func (r *alignRef) walk(next, live []*Node) (places []alignRefPlace, walked bool) {
	if len(next) == 0 || len(live) == 0 {
		return nil, true
	}
	places, shared, sharedLive := alignRefSubsequence(next, live, r.sameKey)
	if shared == 0 || sharedLive == 0 {
		return nil, true
	}
	d := shared + sharedLive - 2*len(places)
	charge := (d+1)*(d+1) + (2*d+1)*min(shared, sharedLive)
	if charge > r.left {
		r.left, r.fellBack = -1, true
		return nil, false
	}
	r.left -= charge
	r.charged += charge
	return places, true
}

// pair records a pair and queues its children. Each block pairs once: a second pair is a fault
// of the reference itself.
func (r *alignRef) pair(held *Node, paired alignedPair) {
	if _, twice := r.pairs[held]; twice || r.taken[paired.next] {
		panic(fmt.Sprintf("the reference pairs live %s or uploaded %s twice", r.path[held], r.path[paired.next]))
	}
	r.pairs[held] = paired
	r.taken[paired.next] = true
	r.queue = append(r.queue, alignRefParents{live: held, next: paired.next})
}

// alignChildren is one pair of parents. The anchors are the unique pairs that one longest common
// subsequence of the two child lists keeps, taken from the front (alignRefSubsequence); a block
// whose unique pair stands under other parents holds no key of the other list, so the
// subsequence leaves it out. Past the budget they are the longest run of the unique pairs under
// the two parents, read in live order, whose uploaded places increase (alignRefIncreasing). The
// unique pairs left out are moves. The children between two anchors, without the blocks of
// unique pairs, form a gap.
func (r *alignRef) alignChildren(liveParent, nextParent *Node) {
	liveKids, nextKids := blockChildren(liveParent), blockChildren(nextParent)
	places, walked := r.walk(nextKids, liveKids)
	if !walked {
		for at, held := range liveKids {
			if uploaded := r.partner[held]; uploaded != nil && r.parent[uploaded] == nextParent {
				places = append(places, alignRefPlace{next: r.index[uploaded], live: at})
			}
		}
		places = alignRefIncreasing(places)
	}
	var anchors []alignRefPlace
	for _, place := range places {
		if held := liveKids[place.live]; r.partner[nextKids[place.next]] == held {
			anchors = append(anchors, place)
			r.anchor[held] = true
		}
	}
	from := alignRefPlace{next: -1, live: -1}
	for _, place := range append(anchors, alignRefPlace{next: len(nextKids), live: len(liveKids)}) {
		r.alignGap(r.gapBlocks(liveKids[from.live+1:place.live]), r.gapBlocks(nextKids[from.next+1:place.next]))
		from = place
	}
}

func (r *alignRef) gapBlocks(run []*Node) []*Node {
	var gap []*Node
	for _, block := range run {
		if r.partner[block] == nil {
			gap = append(gap, block)
		}
	}
	return gap
}

// alignGap is the anchor step once more inside one gap, a key unique where it occurs once on
// each side of the gap: the unique pairs one longest common subsequence of the gap's keys keeps
// are gap anchors, or past the budget the longest run of them whose places increase, and the
// others pair with nothing and stand in no sub-gap.
func (r *alignRef) alignGap(liveGap, nextGap []*Node) {
	r.gaps = append(r.gaps, alignRefRun{live: liveGap, next: nextGap})
	once := map[*Node]bool{}
	var candidates []alignRefPlace
	for at, held := range liveGap {
		inLive, inNext, nextAt := 0, 0, -1
		for _, other := range liveGap {
			if r.sameKey(other, held) {
				inLive++
			}
		}
		for place, uploaded := range nextGap {
			if r.sameKey(uploaded, held) {
				inNext, nextAt = inNext+1, place
			}
		}
		if inLive == 1 && inNext == 1 {
			once[held], once[nextGap[nextAt]] = true, true
			candidates = append(candidates, alignRefPlace{next: nextAt, live: at})
		}
	}
	places, walked := r.walk(nextGap, liveGap)
	if !walked {
		places = alignRefIncreasing(candidates)
	}
	var anchors []alignRefPlace
	for _, place := range places {
		if once[nextGap[place.next]] {
			anchors = append(anchors, place)
		}
	}
	without := func(run []*Node) []*Node {
		return slices.DeleteFunc(slices.Clone(run), func(block *Node) bool { return once[block] })
	}
	from := alignRefPlace{next: -1, live: -1}
	for _, place := range append(anchors, alignRefPlace{next: len(nextGap), live: len(liveGap)}) {
		r.alignSubGap(without(liveGap[from.live+1:place.live]), without(nextGap[from.next+1:place.next]))
		if place.live < len(liveGap) {
			r.pair(liveGap[place.live], alignedPair{next: nextGap[place.next], kind: pairGapUnique, standsIn: true, carries: true})
		}
		from = place
	}
}

// alignSubGap pairs a sub-gap's common prefix of equal keys, then its common suffix, then one
// longest common subsequence of what lies between (alignRefSubsequence), and aligns each run
// between two of those pairs (alignRun). A pair stands in where the sub-gap holds as many blocks
// of its key on one side as on the other. Past the budget the middle has no subsequence: it goes
// to alignRun as one run, without the blocks of a key it holds on both sides, which neither rule
// there may pair.
func (r *alignRef) alignSubGap(liveRun, nextRun []*Node) {
	r.subGaps = append(r.subGaps, alignRefRun{live: liveRun, next: nextRun})
	n, m := len(nextRun), len(liveRun)
	prefix := 0
	for prefix < n && prefix < m && r.sameKey(nextRun[prefix], liveRun[prefix]) {
		prefix++
	}
	suffix := 0
	for prefix+suffix < n && prefix+suffix < m && r.sameKey(nextRun[n-1-suffix], liveRun[m-1-suffix]) {
		suffix++
	}
	liveMiddle, nextMiddle := liveRun[prefix:m-suffix], nextRun[prefix:n-suffix]
	middle, walked := r.walk(nextMiddle, liveMiddle)
	var places []alignRefPlace
	for at := range prefix {
		places = append(places, alignRefPlace{next: at, live: at})
	}
	for _, place := range middle {
		places = append(places, alignRefPlace{next: place.next + prefix, live: place.live + prefix})
	}
	for back := suffix; back > 0; back-- {
		places = append(places, alignRefPlace{next: n - back, live: m - back})
	}
	onlyHere := func(run, other []*Node) []*Node {
		if walked {
			return run
		}
		return slices.DeleteFunc(slices.Clone(run), func(block *Node) bool {
			return slices.ContainsFunc(other, func(held *Node) bool { return r.sameKey(held, block) })
		})
	}
	keyCount := func(run []*Node, block *Node) int {
		count := 0
		for _, other := range run {
			if r.sameKey(other, block) {
				count++
			}
		}
		return count
	}
	from := alignRefPlace{next: -1, live: -1}
	for _, place := range append(places, alignRefPlace{next: n, live: m}) {
		r.alignRun(onlyHere(liveRun[from.live+1:place.live], nextMiddle), onlyHere(nextRun[from.next+1:place.next], liveMiddle))
		if place.live < m {
			held, uploaded := liveRun[place.live], nextRun[place.next]
			standsIn := keyCount(liveRun, held) == keyCount(nextRun, uploaded)
			r.pair(held, alignedPair{next: uploaded, kind: pairRepeated, standsIn: standsIn, carries: true})
		}
		from = place
	}
}

// alignRun aligns the run left between two pairs of a sub-gap, where no two blocks share a key.
// An uploaded block whose markdown names an id stands only for a live block of its content
// holding that id, so neither rule here weighs it. The run rule, updateChildren's, pairs blocks
// for their ids: a block of one type at the left or the right end is kept, by the larger child
// equality factor where both ends are, and a stretch of blocks of other types that neither end
// keeps is passed; a typed block it keeps it leaves unpaired, since a typed block whose markdown
// does not name the live id is another block. Block children hold no text run, so the rule's
// step past a text run never applies here. The fourth rule then says which blocks stand in,
// changed in place: one live block against one uploaded block whatever their types, and in a
// longer run a block whose type occurs once on each side against the block of its type, where
// that pair crosses no other such pair and no pair the run rule kept, since a block that changed
// places with another is not in place. A run-rule pair stands in where the fourth rule makes the
// same pair; a pair of the fourth rule alone stands in and carries no id of its own, while the
// pairs found among its children carry theirs.
func (r *alignRef) alignRun(liveRun, nextRun []*Node) {
	nextRun = slices.DeleteFunc(slices.Clone(nextRun), func(block *Node) bool {
		_, names := r.named[block]
		return names
	})
	if len(liveRun) == 0 || len(nextRun) == 0 {
		return
	}
	var kept []alignRefPlace
	left, right := 0, 0
	for len(liveRun)-left-right > 0 && len(nextRun)-left-right > 0 {
		leftLive, leftNext := liveRun[left], nextRun[left]
		rightLive, rightNext := liveRun[len(liveRun)-right-1], nextRun[len(nextRun)-right-1]
		leftMatches, rightMatches := leftLive.Type == leftNext.Type, rightLive.Type == rightNext.Type
		if leftMatches && rightMatches {
			if r.equalityFactor(leftNext, leftLive) < r.equalityFactor(rightNext, rightLive) {
				leftMatches = false
			} else {
				rightMatches = false
			}
		}
		switch {
		case leftMatches:
			if !IsTypedBlock(leftNext.Type) {
				kept = append(kept, alignRefPlace{next: left, live: left})
			}
			left++
		case rightMatches:
			if !IsTypedBlock(rightNext.Type) {
				kept = append(kept, alignRefPlace{next: len(nextRun) - right - 1, live: len(liveRun) - right - 1})
			}
			right++
		default:
			run := 1
			for left+run < len(liveRun)-right && left+run < len(nextRun)-right && liveRun[left+run].Type != nextRun[left+run].Type {
				run++
			}
			left += run
		}
	}

	stands := map[*Node]*Node{}
	if len(liveRun) == 1 && len(nextRun) == 1 {
		stands[liveRun[0]] = nextRun[0]
	} else {
		liveTypes, nextTypes := map[string]int{}, map[string]int{}
		nextOfType := map[string]int{}
		for _, held := range liveRun {
			liveTypes[held.Type]++
		}
		for at, uploaded := range nextRun {
			nextTypes[uploaded.Type]++
			nextOfType[uploaded.Type] = at
		}
		var once []alignRefPlace
		for at, held := range liveRun {
			if liveTypes[held.Type] == 1 && nextTypes[held.Type] == 1 {
				once = append(once, alignRefPlace{next: nextOfType[held.Type], live: at})
			}
		}
		for _, place := range once {
			crosses := false
			for _, other := range slices.Concat(once, kept) {
				crosses = crosses || other.live < place.live && other.next > place.next || other.live > place.live && other.next < place.next
			}
			if !crosses {
				stands[liveRun[place.live]] = nextRun[place.next]
			}
		}
	}

	for _, place := range kept {
		held, uploaded := liveRun[place.live], nextRun[place.next]
		r.pair(held, alignedPair{next: uploaded, kind: pairChanged, standsIn: stands[held] == uploaded, carries: true})
	}
	for _, held := range liveRun {
		if uploaded, stood := stands[held]; stood {
			if _, paired := r.pairs[held]; !paired {
				r.pair(held, alignedPair{next: uploaded, kind: pairChanged, standsIn: true})
			}
		}
	}
}

// equalityFactor is updateChildren's child equality factor, read deeply: how many of next's and
// live's children, normalized as updateChildren reads them, hold one content class in their
// common prefix and suffix.
func (r *alignRef) equalityFactor(next, live *Node) int {
	nextKids, liveKids := appendPNodeContent(nil, next.Children), appendPNodeContent(nil, live.Children)
	same := func(x, y normalizedChild) bool {
		if x.isText() != y.isText() {
			return false
		}
		if !x.isText() {
			return r.sameClass(x.element, y.element)
		}
		return slices.EqualFunc(x.text, y.text, r.sameClass)
	}
	limit := min(len(nextKids), len(liveKids))
	left := 0
	for left < limit && same(nextKids[left], liveKids[left]) {
		left++
	}
	right := 0
	for left+right < limit && same(nextKids[len(nextKids)-right-1], liveKids[len(liveKids)-right-1]) {
		right++
	}
	return left + right
}

// alignRefSubsequence is the longest common subsequence of next and live under same that a walk
// of the table of suffix lengths takes from the start, once each run is cut down to the blocks
// whose key the other run holds, of which next holds shared and live sharedLive: a pair where
// the two blocks share a key, else a step past the uploaded block where that keeps the longest
// length, else a step past the live block. The places are indexes into next and live as given.
func alignRefSubsequence(next, live []*Node, same func(a, b *Node) bool) (places []alignRefPlace, shared, sharedLive int) {
	held := func(block *Node, run []*Node) bool {
		return slices.ContainsFunc(run, func(other *Node) bool { return same(block, other) })
	}
	var nextAt, liveAt []int
	for at, block := range next {
		if held(block, live) {
			nextAt = append(nextAt, at)
		}
	}
	for at, block := range live {
		if held(block, next) {
			liveAt = append(liveAt, at)
		}
	}
	n, m := len(nextAt), len(liveAt)
	equal := make([][]bool, n)
	longest := make([][]int, n+1)
	for i := range longest {
		longest[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		equal[i] = make([]bool, m)
		for j := m - 1; j >= 0; j-- {
			equal[i][j] = same(next[nextAt[i]], live[liveAt[j]])
			if equal[i][j] {
				longest[i][j] = longest[i+1][j+1] + 1
			} else {
				longest[i][j] = max(longest[i+1][j], longest[i][j+1])
			}
		}
	}
	for i, j := 0, 0; i < n && j < m; {
		switch {
		case equal[i][j]:
			places = append(places, alignRefPlace{next: nextAt[i], live: liveAt[j]})
			i, j = i+1, j+1
		case longest[i+1][j] >= longest[i][j+1]:
			i++
		default:
			j++
		}
	}
	return places, n, m
}

// alignRefIncreasing is the longest run of places, given in live order, whose uploaded places
// increase, with ties taken from the front: longest[x] is the length of the longest such run that
// starts at place x, from a table over every later place; the run starts at the first place
// whose longest is largest, and then takes each time the first later place that continues it.
func alignRefIncreasing(places []alignRefPlace) []alignRefPlace {
	longest := make([]int, len(places))
	length := 0
	for at := len(places) - 1; at >= 0; at-- {
		longest[at] = 1
		for later := at + 1; later < len(places); later++ {
			if places[later].next > places[at].next {
				longest[at] = max(longest[at], longest[later]+1)
			}
		}
		length = max(length, longest[at])
	}
	var run []alignRefPlace
	for at := 0; at < len(places) && length > 0; at++ {
		if longest[at] == length && (len(run) == 0 || places[at].next > run[len(run)-1].next) {
			run = append(run, places[at])
			length--
		}
	}
	return run
}

// carriedIDs is the live id each uploaded block takes over pairs: each pair that carries gives
// the live block's id, but a changed pair gives it only to an untyped container. No id goes onto
// a block whose markdown names one, nor is any id carried that the upload names anywhere or that
// no row could store (storedBlockID). Where two pairs would carry one id - a repeat the live
// document holds - the first block in the upload's order keeps it, as EnsureBlockIDs keeps it.
func (r *alignRef) carriedIDs(pairs map[*Node]alignedPair) map[*Node]string {
	from := map[*Node]*Node{}
	for held, paired := range pairs {
		from[paired.next] = held
	}
	carried := map[*Node]string{}
	given := map[string]bool{}
	for _, uploaded := range r.nextBlocks {
		held := from[uploaded]
		if held == nil {
			continue
		}
		paired := pairs[held]
		if !paired.carries || paired.kind == pairChanged && !isUntypedContainer(uploaded.Type) {
			continue
		}
		if _, names := r.written[r.path[uploaded]]; names {
			continue
		}
		id, storable := storedBlockID(held)
		if !storable || r.namedIDs[id] || given[id] {
			continue
		}
		carried[uploaded] = id
		given[id] = true
	}
	return carried
}

// expectedIDs is the id each uploaded block ends with after the parse over pairs, by path: the
// id its markdown names, the live id carried to it, or "" for a fresh one.
func (r *alignRef) expectedIDs(pairs map[*Node]alignedPair) map[string]string {
	carried := r.carriedIDs(pairs)
	ids := make(map[string]string, len(r.nextBlocks))
	for _, uploaded := range r.nextBlocks {
		path := r.path[uploaded]
		if id, names := r.written[path]; names {
			ids[path] = id
			continue
		}
		ids[path] = carried[uploaded]
	}
	return ids
}
