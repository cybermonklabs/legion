package pmdoc

import "slices"

// settleStandIns decides which pairs stand in for their live blocks, in one pass over the live
// blocks from the largest to the smallest, in document order among blocks of one size: a block
// holds more blocks than every block below it, so each block's ancestors, and every block that
// could hold a copy of its content, are decided before it. It reads a block's content as an
// upload can write it (writtenKey): an upload drops every attribute value outside the schema, so
// such a value tells no block apart.
//
// A block's place is a place of the children of its nearest ancestor pair that stands in, the two
// roots counting as one: the place that holds the block, or its ancestor below that pair. Two
// parents' children lie in places between landmarks (childPlaces), each landmark, or each group of
// landmarks that cross, a place of its own, and a place counts every block below its children, on
// each side. The places of every paired parent are read once, in document order, before any pair
// is decided, since their walks are charged to the budget in that order.
//
// A pair of a content that occurs once in each tree, or of an id:X key, stands in wherever it
// stands. Another pair of one content stands in only where its two blocks lie in one place that
// is no group, that place holds as many blocks of that content in the upload as in the live
// document, no ancestor pair below its place is one where another block could be the one the
// upload holds (blurred), and, where the place holds more than one, each of them is paired with
// one in the place on the other side, and either they are all children of one pair of parents,
// each live one paired with an uploaded one in order, or no container between the block and its
// place could be another block of its own run holding a copy (told). Where one of these fails, the
// text cannot tell which of them is the live one. A landmark that repeats elsewhere stands in this
// way too, in its own place, so only where it pairs with the uploaded landmark of its content.
// A changed pair stands in only where the run rule marked it in place (inPlace), its parent is a
// root or stands in, its place is no group, no live block holds the uploaded block's content, no
// uploaded block without a partner of its content holds the live block's content, and no other
// live block of its place holds that content: each of those could be the block the upload kept or
// moved there. An unchanged block whose parent stands in counts only its own place, so a copy
// pasted into another place takes no anchor from it.
func (a *aligner) settleStandIns(live, next *Node) {
	liveSide, nextSide := a.readPlaces(live), a.readPlaces(next)
	partnered := map[*Node]bool{}
	for held, pair := range a.pairs {
		if a.writtenKey(held) == a.writtenKey(pair.next) {
			partnered[pair.next] = true
		}
	}
	unpartnered := map[blockKey]bool{}
	for _, uploaded := range nextSide.blocks {
		if !partnered[uploaded] {
			unpartnered[a.writtenKey(uploaded)] = true
		}
	}
	unique := func(held *Node, pair alignedPair) bool {
		key := a.writtenKey(held)
		return key == a.writtenKey(pair.next) && len(liveSide.positions[key]) == 1 && len(nextSide.positions[key]) == 1
	}
	// places is the places of each live parent's children and of its uploaded partner's, read for
	// the root and for each paired live block that has children; placesOf answers false for a live
	// parent with no partner.
	numbers := map[blockKey]int{}
	places := map[*Node]childPlaces{live: a.childPlaces(liveSide, nextSide, live, next, numbers)}
	for _, block := range liveSide.blocks {
		if pair, paired := a.pairs[block]; paired && len(blockChildren(block)) > 0 {
			places[block] = a.childPlaces(liveSide, nextSide, block, pair.next, numbers)
		}
	}
	placesOf := func(above *Node) (childPlaces, bool) {
		read, ok := places[above]
		return read, ok
	}
	// place is each live block's nearest ancestor pair that stands in, and that ancestor's child
	// that holds the block or is it, read once every ancestor of the block is decided. blurred is
	// each paired live block that does not stand in where another block could be the one the upload
	// holds there: its uploaded block, or that of an ancestor below its place, holds the content of
	// another live block, or an uploaded block without a partner of its content holds the live
	// block's.
	type blockPlace struct{ above, child *Node }
	place := map[*Node]blockPlace{}
	var placeOf func(block *Node) blockPlace
	placeOf = func(block *Node) blockPlace {
		if at, read := place[block]; read {
			return at
		}
		at := blockPlace{above: a.parent[block], child: block}
		if at.above != live && !a.pairs[at.above].standsIn {
			at = placeOf(at.above)
		}
		place[block] = at
		return at
	}
	blurred := map[*Node]bool{}
	type placeKey struct {
		above *Node
		place int
		key   blockKey
	}
	// copiesOf is, for the blocks of one content in a place, whether each is paired with one in
	// the place on the other side, and whether they are also all children of one pair of
	// parents, paired in order. openCopies is the positions, in document order, of the live blocks
	// of one content in a place that lie below no block of the place that stands in.
	type placeCopies struct{ paired, inOrder bool }
	copiesOf := map[placeKey]placeCopies{}
	openCopies := map[placeKey][]int{}
	// told reports whether every container between held and its place at is told apart from the
	// other blocks of its run: no container lies in a group of crossing landmarks, and in each
	// container's run among its parent's children, no other block has a copy of held's content
	// below it, leaving out a copy below a block of the run that stands in. The copies of the run's
	// own blocks are its children of that content, which count for nothing.
	told := func(held *Node, at blockPlace, id placeKey, liveSpan gapSpan) bool {
		open, read := openCopies[id]
		if !read {
			for _, position := range liveSide.within(id.key, liveSpan) {
				if placeOf(liveSide.blocks[position]).above == at.above {
					open = append(open, position)
				}
			}
			openCopies[id] = open
		}
		for container := a.parent[held]; container != at.above; container = a.parent[container] {
			around, ok := placesOf(a.parent[container])
			if !ok {
				return false
			}
			own := around.placeOf[container]
			if around.grouped[own] {
				return false
			}
			outside := countWithin(open, around.spans[0][own]) - countWithin(open, gapSpan{from: liveSide.at[container], to: liveSide.end[container]})
			if outside > around.children[childContent{place: own, key: id.key}] {
				return false
			}
		}
		return true
	}
	order := slices.Clone(liveSide.blocks)
	slices.SortStableFunc(order, func(x, y *Node) int {
		return (liveSide.end[y] - liveSide.at[y]) - (liveSide.end[x] - liveSide.at[x])
	})
	for _, held := range order {
		parent := a.parent[held]
		pair, paired := a.pairs[held]
		if !paired {
			continue
		}
		key, nextKey := a.writtenKey(held), a.writtenKey(pair.next)
		switch {
		case unique(held, pair):
			pair.standsIn = true
		case key == nextKey:
			at := placeOf(held)
			around, _ := placesOf(at.above)
			id := placeKey{above: at.above, place: around.placeOf[at.child], key: key}
			liveSpan, nextSpan := around.spans[0][id.place], around.spans[1][id.place]
			liveCopies, nextCopies := liveSide.within(key, liveSpan), nextSide.within(key, nextSpan)
			pair.standsIn = !around.grouped[id.place] && nextSpan.holds(nextSide.at[pair.next]) &&
				len(liveCopies) == len(nextCopies) && (at.child == held || !blurred[parent])
			if pair.standsIn && len(liveCopies) > 1 {
				copies, read := copiesOf[id]
				if !read {
					copies.paired = a.copiesPaired(liveSide, nextSide, liveCopies, nextSpan, key)
					copies.inOrder = copies.paired && a.pairedInOrder(liveSide, nextSide, liveCopies, nextCopies)
					copiesOf[id] = copies
				}
				// The copies in order guard the pairs, read from keys, against the places, read
				// from the written content, which only a value no markdown writes can make differ:
				// a block stands in by them only where every uploaded copy is one of the same
				// parents' children, in order.
				pair.standsIn = copies.inOrder || copies.paired && told(held, at, id, liveSpan)
			}
		default:
			pair.standsIn = pair.inPlace && (parent == live || a.pairs[parent].standsIn) &&
				len(liveSide.positions[nextKey]) == 0 && !unpartnered[key]
			if pair.standsIn {
				around, _ := placesOf(parent)
				own := around.placeOf[held]
				pair.standsIn = !around.grouped[own] && len(liveSide.within(key, around.spans[0][own])) == 1
			}
		}
		if !pair.standsIn {
			others := len(liveSide.positions[nextKey])
			if key == nextKey {
				others--
			}
			blurred[held] = others > 0 || unpartnered[key] || placeOf(held).child != held && blurred[parent]
		}
		a.pairs[held] = pair
	}
}

// childPlaces is the places of two parents' children, a live one and its uploaded partner: the
// spans of each place on each side, in order, the place of each of the live parent's children,
// how many of the live parent's children of each content each place holds, and whether each place
// is a group of landmarks that cross.
type childPlaces struct {
	spans    [2][]gapSpan
	placeOf  map[*Node]int
	children map[childContent]int
	grouped  []bool
}

// childContent is one content in one place of a parent's children.
type childContent struct {
	place int
	key   blockKey
}

// childSpan is a landmark among two parents' children, or a group of landmarks that cross each
// other with every child between them: the indexes of its first and last child on each side, and
// its landmarks by their indexes.
type childSpan struct {
	liveFrom, liveTo, nextFrom, nextTo int
	marks                              []anchorPlace
}

// markSpan is the span of one landmark alone.
func markSpan(mark anchorPlace) childSpan {
	return childSpan{liveFrom: mark.live, liveTo: mark.live, nextFrom: mark.next, nextTo: mark.next, marks: []anchorPlace{mark}}
}

// childPlaces reads the places of above's children and of aboveNext's by their written content
// (writtenKey, numbered in numbers), as the alignment reads its anchors, but never from its pairs,
// whose keys count values no markdown writes. The landmarks are the pairs of a content that
// occurs once in each whole tree that stand as landmarks (landmarkSpans), and inside each gap
// between those, the pairs of a content that occurs once on each side of the gap that do.
// Landmarks that cross are one group with every child between them (crossingGroups). Each
// landmark or group is a place of its own, and each run of children between two, or before the
// first or after the last, is a place. A landmark of a group is a place of its own too, its block
// and the block of its content on the other side, so it stands in by its own rule, and only the
// group's other blocks lie in the group's place. Where a walk or a check passes the budget, the
// landmarks are the longest increasing run of the first level's pairs alone, as the alignment's
// fallback takes its anchors.
func (a *aligner) childPlaces(liveSide, nextSide *placeSide, above, aboveNext *Node, numbers map[blockKey]int) childPlaces {
	liveKids, nextKids := blockChildren(above), blockChildren(aboveNext)
	liveKeys, nextKeys := a.writtenNumbers(liveKids, numbers), a.writtenNumbers(nextKids, numbers)
	nextAt := make(map[int]int, len(nextKeys))
	for at, key := range nextKeys {
		nextAt[key] = at
	}
	var whole []anchorPlace
	for at, kid := range liveKids {
		key := a.writtenKey(kid)
		if len(liveSide.positions[key]) != 1 || len(nextSide.positions[key]) != 1 {
			continue
		}
		if to, held := nextAt[liveKeys[at]]; held {
			whole = append(whole, anchorPlace{next: to, live: at})
		}
	}
	groups, ok := a.landmarkSpans(liveKeys, nextKeys, whole)
	if !ok {
		groups = nil
		for _, mark := range increasingPlaces(whole) {
			groups = append(groups, markSpan(mark))
		}
	}
	read := childPlaces{placeOf: map[*Node]int{}, children: map[childContent]int{}}
	read.spans = [2][]gapSpan{liveSide.places(liveKids, groups, true, read.placeOf), nextSide.places(nextKids, groups, false, nil)}
	read.grouped = make([]bool, len(read.spans[0]))
	for at, group := range groups {
		if len(group.marks) == 1 {
			continue
		}
		read.grouped[2*at+1] = true
		for _, mark := range group.marks {
			live, next := liveKids[mark.live], nextKids[mark.next]
			read.placeOf[live] = len(read.grouped)
			read.spans[0] = append(read.spans[0], gapSpan{from: liveSide.at[live], to: liveSide.end[live]})
			read.spans[1] = append(read.spans[1], gapSpan{from: nextSide.at[next], to: nextSide.end[next]})
			read.grouped = append(read.grouped, false)
		}
	}
	for _, kid := range liveKids {
		read.children[childContent{place: read.placeOf[kid], key: a.writtenKey(kid)}]++
	}
	return read
}

// landmarkSpans is the landmark spans of two parents' children, by the numbers of their written
// keys, given whole, the pairs of a content that occurs once in each whole tree: the landmarks
// among those pairs (landmarks), grouped where they cross, and inside each gap between those
// groups, without the pairs of whole that are no landmarks, the spans gapSpans reads. It answers
// false where a walk or a check passed the budget.
func (a *aligner) landmarkSpans(liveKeys, nextKeys []int, whole []anchorPlace) ([]childSpan, bool) {
	marks, dropped, ok := a.landmarks(liveKeys, nextKeys, whole)
	if !ok {
		return nil, false
	}
	moved := [2]map[int]bool{{}, {}}
	for _, pair := range dropped {
		moved[0][pair.live], moved[1][pair.next] = true, true
	}
	outer := crossingGroups(marks)
	var spans []childSpan
	liveFrom, nextFrom := 0, 0
	for at := 0; at <= len(outer); at++ {
		liveTo, nextTo := len(liveKeys), len(nextKeys)
		if at < len(outer) {
			liveTo, nextTo = outer[at].liveFrom, outer[at].nextFrom
		}
		var liveAt, nextAt []int
		for index := liveFrom; index < liveTo; index++ {
			if !moved[0][index] {
				liveAt = append(liveAt, index)
			}
		}
		for index := nextFrom; index < nextTo; index++ {
			if !moved[1][index] {
				nextAt = append(nextAt, index)
			}
		}
		inner, ok := a.gapSpans(liveKeys, nextKeys, liveAt, nextAt)
		if !ok {
			return nil, false
		}
		spans = append(spans, inner...)
		if at < len(outer) {
			spans = append(spans, outer[at])
			liveFrom, nextFrom = outer[at].liveTo+1, outer[at].nextTo+1
		}
	}
	return spans, true
}

// gapSpans is the landmark spans inside one gap, whose children are those at liveAt and nextAt
// among the parents' children: the landmarks among the pairs of a content that occurs once on
// each side of the gap (landmarks), grouped where they cross, by the indexes of the parents'
// children. It answers false where a walk or a check passed the budget.
func (a *aligner) gapSpans(liveKeys, nextKeys []int, liveAt, nextAt []int) ([]childSpan, bool) {
	gapLive, gapNext := make([]int, len(liveAt)), make([]int, len(nextAt))
	counts, nextOf := map[int][2]int{}, map[int]int{}
	for at, index := range liveAt {
		gapLive[at] = liveKeys[index]
		count := counts[gapLive[at]]
		count[0]++
		counts[gapLive[at]] = count
	}
	for at, index := range nextAt {
		gapNext[at] = nextKeys[index]
		count := counts[gapNext[at]]
		count[1]++
		counts[gapNext[at]] = count
		nextOf[gapNext[at]] = at
	}
	var once []anchorPlace
	for at, key := range gapLive {
		if counts[key] == [2]int{1, 1} {
			once = append(once, anchorPlace{next: nextOf[key], live: at})
		}
	}
	marks, _, ok := a.landmarks(gapLive, gapNext, once)
	if !ok {
		return nil, false
	}
	groups := crossingGroups(marks)
	for at, group := range groups {
		mapped := make([]anchorPlace, len(group.marks))
		for index, mark := range group.marks {
			mapped[index] = anchorPlace{next: nextAt[mark.next], live: liveAt[mark.live]}
		}
		groups[at] = childSpan{liveFrom: liveAt[group.liveFrom], liveTo: liveAt[group.liveTo], nextFrom: nextAt[group.nextFrom], nextTo: nextAt[group.nextTo], marks: mapped}
	}
	return groups, true
}

// landmarks is which of pairs, in live order, of a content that occurs once on each side of one
// level's runs of written keys, live and next, stand as landmarks, and which drop as moves. A pair
// is a landmark where some longest common subsequence of the two runs holds it: where the walk's
// subsequence (subsequence) holds it, or where the longest before it and the longest after it,
// with the pair between, are as long. Where leaving the pair out makes the subsequence strictly
// longer, it drops only where, for each other content that the walk's subsequence pairs, whose
// paired blocks before it differ in number between the runs, every paired block of that content
// stands on one side of it in each run: a cut and paste moves a run of blocks in one edit, so a
// pair that a content's blocks straddle may have stood while they moved. A block that moves with
// the pair, such as its section's own paragraph, is paired with nothing and counts for nothing.
// Each such check of the contents is charged to the budget, one for each content the subsequence
// pairs more than once, and so are the two walks' reads of the runs before them, one for each
// block of the level, which the walk's own charge leaves out. It answers false where a walk or a
// check passed the budget.
func (a *aligner) landmarks(live, next []int, pairs []anchorPlace) (marks, dropped []anchorPlace, ok bool) {
	if len(pairs) == 0 {
		return nil, nil, true
	}
	full, walked := a.subsequence(next, live)
	if !walked {
		return nil, nil, false
	}
	// The places of the subsequence increase on both sides, so the shorter of the counts of those
	// before a pair on each side is how many lie before it on both, and the same after it.
	around := func(at func(anchorPlace) int, value int) (before, after int) {
		before, _ = slices.BinarySearchFunc(full, value, func(place anchorPlace, value int) int { return at(place) - value })
		past, _ := slices.BinarySearchFunc(full, value+1, func(place anchorPlace, value int) int { return at(place) - value })
		return before, len(full) - past
	}
	positions := map[int][2][]int{}
	for _, place := range full {
		held := positions[live[place.live]]
		held[0], held[1] = append(held[0], place.live), append(held[1], place.next)
		positions[live[place.live]] = held
	}
	var repeated [][2][]int
	for _, held := range positions {
		if len(held[0]) > 1 {
			repeated = append(repeated, held)
		}
	}
	oneSide := func(pair anchorPlace) bool {
		for _, held := range repeated {
			liveBefore, _ := slices.BinarySearch(held[0], pair.live)
			nextBefore, _ := slices.BinarySearch(held[1], pair.next)
			if liveBefore != nextBefore && (liveBefore != 0 && liveBefore != len(held[0]) || nextBefore != 0 && nextBefore != len(held[1])) {
				return false
			}
		}
		return true
	}
	// The walks before and after a pair read the runs without the keys the other side's part
	// lacks, as subsequence reads them, by where each key first and last stands on each side, so
	// that each pair's reads index slices rather than build maps. The keys are numbered for this
	// level, so the slices are as long as the level's contents.
	var first, last, runs [2][]int
	read := func() {
		local := map[int]int{}
		runs = [2][]int{make([]int, len(live)), make([]int, len(next))}
		for side, run := range [2][]int{live, next} {
			for at, key := range run {
				number, known := local[key]
				if !known {
					number = len(local)
					local[key] = number
					for each := range 2 {
						first[each], last[each] = append(first[each], -1), append(last[each], -1)
					}
				}
				runs[side][at] = number
				if first[side][number] < 0 {
					first[side][number] = at
				}
				last[side][number] = at
			}
		}
	}
	var liveKept, nextKept []int
	part := func(pair anchorPlace, before bool) (int, bool) {
		if runs[0] == nil {
			read()
		}
		liveKept, nextKept = liveKept[:0], nextKept[:0]
		if before {
			for _, key := range runs[0][:pair.live] {
				if at := first[1][key]; at >= 0 && at < pair.next {
					liveKept = append(liveKept, key)
				}
			}
			for _, key := range runs[1][:pair.next] {
				if at := first[0][key]; at >= 0 && at < pair.live {
					nextKept = append(nextKept, key)
				}
			}
		} else {
			for _, key := range runs[0][pair.live+1:] {
				if last[1][key] > pair.next {
					liveKept = append(liveKept, key)
				}
			}
			for _, key := range runs[1][pair.next+1:] {
				if last[0][key] > pair.live {
					nextKept = append(nextKept, key)
				}
			}
		}
		held, walked := a.walked(nextKept, liveKept)
		return len(held), walked
	}
	for _, pair := range pairs {
		liveBefore, liveAfter := around(func(place anchorPlace) int { return place.live }, pair.live)
		nextBefore, nextAfter := around(func(place anchorPlace) int { return place.next }, pair.next)
		if min(liveBefore, nextBefore)+1+min(liveAfter, nextAfter) == len(full) {
			marks = append(marks, pair)
			continue
		}
		if len(repeated) > 0 {
			if !a.spend(len(repeated)) {
				return nil, nil, false
			}
			if !oneSide(pair) {
				marks = append(marks, pair)
				continue
			}
		}
		if !a.spend(len(live) + len(next)) {
			return nil, nil, false
		}
		before, walked := part(pair, true)
		if !walked {
			return nil, nil, false
		}
		after, walked := part(pair, false)
		if !walked {
			return nil, nil, false
		}
		if before+1+after == len(full) {
			marks = append(marks, pair)
		} else {
			dropped = append(dropped, pair)
		}
	}
	return marks, dropped, true
}

// crossingGroups is the spans of marks, landmarks in live order: a landmark alone, or landmarks
// that cross each other, directly or through others, as one span with every child between them on
// either side, since the text cannot show that either of two crossing landmarks stayed. A span's
// landmarks are a run of marks, so each span slices marks once.
func crossingGroups(marks []anchorPlace) []childSpan {
	var groups []childSpan
	var firsts []int
	for at, mark := range marks {
		group, first := childSpan{liveFrom: mark.live, liveTo: mark.live, nextFrom: mark.next, nextTo: mark.next}, at
		for len(groups) > 0 && groups[len(groups)-1].nextTo > group.nextFrom {
			last := groups[len(groups)-1]
			group = childSpan{
				liveFrom: last.liveFrom, liveTo: group.liveTo,
				nextFrom: min(last.nextFrom, group.nextFrom), nextTo: max(last.nextTo, group.nextTo),
			}
			first = firsts[len(firsts)-1]
			groups, firsts = groups[:len(groups)-1], firsts[:len(firsts)-1]
		}
		group.marks = marks[first : at+1]
		groups, firsts = append(groups, group), append(firsts, first)
	}
	return groups
}

// spend charges units of work to the budget, as a walk is charged; one that would pass it spends
// the budget and answers false, so each later step takes its path past the budget too.
func (a *aligner) spend(units int) bool {
	if units > a.budget {
		a.budget, a.fellBack = 0, true
		return false
	}
	a.budget -= units
	a.charged += units
	return true
}

// writtenNumbers is the number of each block's written key (writtenKey) in numbers, in order.
func (a *aligner) writtenNumbers(blocks []*Node, numbers map[blockKey]int) []int {
	keys := make([]int, len(blocks))
	for at, block := range blocks {
		key := a.writtenKey(block)
		number, known := numbers[key]
		if !known {
			number = len(numbers)
			numbers[key] = number
		}
		keys[at] = number
	}
	return keys
}

// countWithin is how many of positions, in increasing order, lie inside span.
func countWithin(positions []int, span gapSpan) int {
	from, _ := slices.BinarySearch(positions, span.from)
	to, _ := slices.BinarySearch(positions, span.to)
	return to - from
}

// writtenKey is a block's key as an upload can write it: an id:X key as it is, and else the
// block's written class.
func (a *aligner) writtenKey(block *Node) blockKey {
	if key := a.keys[block]; key.id != "" {
		return key
	}
	return blockKey{class: a.written[block]}
}

// copiesPaired reports whether each live block of one content in a place, at the document
// positions liveCopies, is paired with an uploaded block of that content inside nextSpan. With
// as many blocks of that content in nextSpan, each of those is then paired too, since no two live
// blocks pair with one uploaded block.
func (a *aligner) copiesPaired(liveSide, nextSide *placeSide, liveCopies []int, nextSpan gapSpan, key blockKey) bool {
	for _, at := range liveCopies {
		pair, paired := a.pairs[liveSide.blocks[at]]
		if !paired || a.writtenKey(pair.next) != key || !nextSpan.holds(nextSide.at[pair.next]) {
			return false
		}
	}
	return true
}

// pairedInOrder reports whether the blocks of one content in a place, at the document positions
// liveCopies and nextCopies, are all children of one pair of parents, each live one paired with
// the uploaded one at its own rank.
func (a *aligner) pairedInOrder(liveSide, nextSide *placeSide, liveCopies, nextCopies []int) bool {
	liveParent, nextParent := a.parent[liveSide.blocks[liveCopies[0]]], a.parent[nextSide.blocks[nextCopies[0]]]
	if liveParent == liveSide.root {
		if nextParent != nextSide.root {
			return false
		}
	} else if pair, paired := a.pairs[liveParent]; !paired || pair.next != nextParent {
		return false
	}
	for rank, at := range liveCopies {
		held, uploaded := liveSide.blocks[at], nextSide.blocks[nextCopies[rank]]
		if a.parent[held] != liveParent || a.parent[uploaded] != nextParent || a.pairs[held].next != uploaded {
			return false
		}
	}
	return true
}

// placeSide is one tree read for the places of settleStandIns: its blocks in document order, the
// position of each block in that order and the position past its last descendant, and the
// positions of each written content's blocks.
type placeSide struct {
	root      *Node
	blocks    []*Node
	at, end   map[*Node]int
	positions map[blockKey][]int
}

// gapSpan is the document positions from up to to (past the last) that one place covers.
type gapSpan struct{ from, to int }

func (s gapSpan) holds(at int) bool { return s.from <= at && at < s.to }

func (a *aligner) readPlaces(root *Node) *placeSide {
	side := &placeSide{root: root, at: map[*Node]int{}, end: map[*Node]int{}, positions: map[blockKey][]int{}}
	var read func(parent *Node)
	read = func(parent *Node) {
		for _, block := range blockChildren(parent) {
			at := len(side.blocks)
			side.at[block] = at
			side.blocks = append(side.blocks, block)
			key := a.writtenKey(block)
			side.positions[key] = append(side.positions[key], at)
			read(block)
			side.end[block] = len(side.blocks)
		}
	}
	read(root)
	return side
}

// places is the spans of the places of kids, one parent's children, in order, given the landmark
// spans of both sides in order, read on the live side or the uploaded one (live): the run before
// the first span, each span alone, each run between two, and the run after the last. It records
// the place of each child in placeOf, where placeOf is not nil.
func (s *placeSide) places(kids []*Node, groups []childSpan, live bool, placeOf map[*Node]int) []gapSpan {
	spans := []gapSpan{{}}
	for at := 0; at < len(kids); at++ {
		if len(groups) > 0 {
			from, to := groups[0].nextFrom, groups[0].nextTo
			if live {
				from, to = groups[0].liveFrom, groups[0].liveTo
			}
			if from == at {
				groups = groups[1:]
				spans = append(spans, gapSpan{from: s.at[kids[from]], to: s.end[kids[to]]}, gapSpan{})
				if placeOf != nil {
					for _, child := range kids[from : to+1] {
						placeOf[child] = len(spans) - 2
					}
				}
				at = to
				continue
			}
		}
		child := kids[at]
		last := &spans[len(spans)-1]
		if last.to == last.from {
			last.from = s.at[child]
		}
		last.to = s.end[child]
		if placeOf != nil {
			placeOf[child] = len(spans) - 1
		}
	}
	return spans
}

// within is the positions of key's blocks inside span, in document order.
func (s *placeSide) within(key blockKey, span gapSpan) []int {
	positions := s.positions[key]
	from, _ := slices.BinarySearch(positions, span.from)
	to, _ := slices.BinarySearch(positions, span.to)
	return positions[from:to]
}
