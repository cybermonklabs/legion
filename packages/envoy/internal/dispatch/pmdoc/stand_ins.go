package pmdoc

import "slices"

// settleStandIns decides which pairs stand in for their live blocks, in one pass over the live
// blocks in document order, so each parent's answer is final before its children's. It reads a
// block's content as an upload can write it (writtenKey): an upload drops every attribute value
// outside the schema, so such a value tells no block apart.
//
// A block's place is a gap of the children of its nearest ancestor pair that stands in, the two
// roots counting as one: the gap that holds the block, or its ancestor below that pair. The gaps
// lie between the children that pair as unique and in order: the pairs of a content that occurs
// once in each tree, in their longest increasing run (increasingPlaces). A place counts every
// block below its gap, on each side.
//
// A pair of a content that occurs once in each tree, or of an id:X key, stands in wherever it
// stands. Another pair of one content stands in only where its two blocks lie in one place, that
// place holds as many blocks of that content in the upload as in the live document, no ancestor
// pair below its place is one where another block could be the one the upload holds (blurred),
// and, where the place holds more than one, each of them is paired with one in the place on the
// other side, and either they are all children of one pair of parents, each live one paired with
// an uploaded one in order, or the block itself is a child of its place's parent. Where one of
// these fails, the text cannot tell which of them is the live one. The blurred check does not see
// a copy under another parent, so a container of the block itself that does not stand in could be
// the one that held another copy.
// A changed pair stands in only where the run rule marked it in place (inPlace), its parent is a
// root or stands in, no live block holds the uploaded block's content, no uploaded block without a
// partner of its content holds the live block's content, and no other live block of its place
// holds that content: each of those could be the block the upload kept or moved there. An
// unchanged block whose parent stands in counts only its own place, so a copy pasted into another
// place takes no anchor from it.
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
	// childGaps is the spans of the gaps of a live parent's children and of its uploaded
	// partner's, and the gap of each of the live parent's children, read for a parent when a place
	// first needs it.
	type childGaps struct {
		spans [2][]gapSpan
		gapOf map[*Node]int
	}
	gaps := map[*Node]childGaps{}
	gapsOf := func(above *Node) childGaps {
		if read, ok := gaps[above]; ok {
			return read
		}
		aboveNext := next
		if above != live {
			aboveNext = a.pairs[above].next
		}
		var places []anchorPlace
		for at, child := range blockChildren(above) {
			if pair, paired := a.pairs[child]; paired && a.parent[pair.next] == aboveNext && unique(child, pair) {
				places = append(places, anchorPlace{next: a.index[pair.next], live: at})
			}
		}
		anchors := increasingPlaces(places)
		liveAnchors, nextAnchors := make([]int, len(anchors)), make([]int, len(anchors))
		for at, anchor := range anchors {
			liveAnchors[at], nextAnchors[at] = anchor.live, anchor.next
		}
		read := childGaps{gapOf: map[*Node]int{}}
		read.spans = [2][]gapSpan{liveSide.gaps(above, liveAnchors, read.gapOf), nextSide.gaps(aboveNext, nextAnchors, nil)}
		gaps[above] = read
		return read
	}
	// place is each live block's nearest ancestor pair that stands in, and that ancestor's child
	// that holds the block or is it. blurred is each paired live block that does not stand in
	// where another block could be the one the upload holds there: its uploaded block, or that of
	// an ancestor below its place, holds the content of another live block, or an uploaded block
	// without a partner of its content holds the live block's.
	type blockPlace struct{ above, child *Node }
	place := map[*Node]blockPlace{}
	blurred := map[*Node]bool{}
	type placeKey struct {
		above *Node
		gap   int
		key   blockKey
	}
	// copiesOf is, for the blocks of one content in a place, whether each is paired with one in
	// the place on the other side, and whether they are also all children of one pair of
	// parents, paired in order.
	type placeCopies struct{ paired, inOrder bool }
	copiesOf := map[placeKey]placeCopies{}
	for _, held := range liveSide.blocks {
		parent := a.parent[held]
		if parent == live || a.pairs[parent].standsIn {
			place[held] = blockPlace{above: parent, child: held}
		} else {
			place[held] = place[parent]
		}
		pair, paired := a.pairs[held]
		if !paired {
			continue
		}
		key, nextKey := a.writtenKey(held), a.writtenKey(pair.next)
		switch {
		case unique(held, pair):
			pair.standsIn = true
		case key == nextKey:
			at := place[held]
			around := gapsOf(at.above)
			gap := around.gapOf[at.child]
			liveSpan, nextSpan := around.spans[0][gap], around.spans[1][gap]
			liveCopies, nextCopies := liveSide.within(key, liveSpan), nextSide.within(key, nextSpan)
			pair.standsIn = nextSpan.holds(nextSide.at[pair.next]) && len(liveCopies) == len(nextCopies) &&
				(at.child == held || !blurred[parent])
			if pair.standsIn && len(liveCopies) > 1 {
				id := placeKey{above: at.above, gap: gap, key: key}
				copies, read := copiesOf[id]
				if !read {
					copies.paired = a.copiesPaired(liveSide, nextSide, liveCopies, nextSpan, key)
					copies.inOrder = copies.paired && a.pairedInOrder(liveSide, nextSide, liveCopies, nextCopies)
					copiesOf[id] = copies
				}
				pair.standsIn = copies.inOrder || copies.paired && at.child == held
			}
		default:
			pair.standsIn = pair.inPlace && (parent == live || a.pairs[parent].standsIn) &&
				len(liveSide.positions[nextKey]) == 0 && !unpartnered[key]
			if pair.standsIn {
				around := gapsOf(parent)
				pair.standsIn = len(liveSide.within(key, around.spans[0][around.gapOf[held]])) == 1
			}
		}
		if !pair.standsIn {
			others := len(liveSide.positions[nextKey])
			if key == nextKey {
				others--
			}
			blurred[held] = others > 0 || unpartnered[key] || place[held].child != held && blurred[parent]
		}
		a.pairs[held] = pair
	}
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

// gapSpan is the document positions from up to to (past the last) that one gap covers.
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

// gaps is the spans of the gaps of parent's children, in order, given the indexes of its anchor
// children in increasing order: one gap before the first anchor, one between each two, and one
// after the last. It records the gap of each child that is no anchor in gapOf, where gapOf is
// not nil.
func (s *placeSide) gaps(parent *Node, anchors []int, gapOf map[*Node]int) []gapSpan {
	spans := []gapSpan{{}}
	for at, child := range blockChildren(parent) {
		if len(anchors) > 0 && anchors[0] == at {
			anchors = anchors[1:]
			spans = append(spans, gapSpan{})
			continue
		}
		last := &spans[len(spans)-1]
		if last.to == last.from {
			last.from = s.at[child]
		}
		last.to = s.end[child]
		if gapOf != nil {
			gapOf[child] = len(spans) - 1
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
