package pmdoc

import "slices"

// The pairs and the stand-ins of an upload come from its readings. A reading matches live blocks
// to uploaded blocks: a pair of one written content is kept unchanged, and a pair of other content
// is kept as an edit in place, where the two are of one type, or two textblocks (a paragraph, a
// heading, a code block) of one text whose type alone changed. Readings rank by, in order: the
// most blocks kept unchanged; the fewest moves; the most blocks kept as an edit in place. A
// container kept unchanged keeps each of its descendants at its own place. An edit in place is a
// pair whose uploaded block is under the match of its parent (the two roots matching each other),
// in the order the reading keeps fixed, so a moved block is never an edit, and an edit that would
// cost a move is a delete and an add in every best reading: leaving it out saves the move.
//
// Moves are counted by blocks: a pair whose uploaded parent is not the match of its live parent
// counts one, and under one parent the kept children outside the longest run that keeps their
// order and holds every edit in place count one each.
//
// A block's pair and the id it carries follow one best reading, chosen the same way each time
// (chosen), so where the readings disagree the live block's id still goes to a block of its
// content where one best reading keeps it. A block stands in only where every reading keeps it at
// that pair (strict), and every reading with a free order too: within one run of a parent's
// children between unique blocks that every reading keeps in place, an edit pair crosses any other
// pair at no cost, since by its exact keys an upload that swaps two blocks and edits them is the
// one that edits each in place. For an unchanged block those readings count no edits (loose):
// they rank by the most blocks kept unchanged, then the fewest moves, an edit pair across two runs
// counting as a move, since the text cannot tell an edit from a delete and an add. For a changed
// block they keep the edits' rank (edited), and the block stands in only where every strict
// reading keeps its edit in order with every unchanged pair of its parent.
//
// The cost. A content that occurs once on each side is kept unchanged in every best reading, and
// so is each block under an unchanged container kept so; then a content with one copy left free
// on each side is kept so too, and this repeats until nothing changes (force). The search reads
// only the blocks still free, part by part (parts). It is charged to the alignment's one budget;
// past it, no free block of the part pairs: none stands in, and each takes a fresh id.
func (a *aligner) align(live, next *Node) *readings {
	r := a.decideReadings(live, next)
	r.apply()
	return r
}

// decideReadings reads the two trees and decides each live block's pair and stand-in.
func (a *aligner) decideReadings(live, next *Node) *readings {
	r := a.newReadings(live, next)
	r.force()
	r.decide()
	return r
}

// readingTree is one tree as the readings read it: its blocks in document order, each with its
// parent (-1 for the root's), its index among its parent's blocks, its block children, the
// position past its last descendant, its written key (writtenKey) and its kind, numbered across
// both trees. A block a written id claims, an uploaded block whose markdown names an id or a live
// typed block holding an id the upload names, is that id's or a new block, so it is never edited
// in place.
type readingTree struct {
	blocks   []*Node
	parent   []int
	sibling  []int
	children [][]int
	roots    []int
	end      []int
	key      []int
	kind     []int
	text     []int
	idKey    []bool
	claimed  []bool
}

// textblockKind is the kind every textblock type shares in readReadingTree's kinds: a bound on
// the edits of a kind counts each textblock, whose type may change where its text does not.
const textblockKind = "\x00textblock"

// readingNames numbers the keys, the kinds and the textblocks' texts of one reading, so both
// trees share them.
type readingNames struct {
	keys  map[blockKey]int
	kinds map[string]int
	texts map[string]int
}

func number[K comparable](numbers map[K]int, name K) int {
	value, known := numbers[name]
	if !known {
		value = len(numbers)
		numbers[name] = value
	}
	return value
}

func (a *aligner) readReadingTree(root *Node, live bool, names readingNames) *readingTree {
	t := &readingTree{}
	var read func(node *Node, parent int)
	read = func(node *Node, parent int) {
		for at, child := range blockChildren(node) {
			block := len(t.blocks)
			key := a.writtenKey(child)
			kind, text := child.Type, -1
			if isTextblock(kind) {
				kind, text = textblockKind, number(names.texts, TextContent(child))
			}
			t.blocks = append(t.blocks, child)
			t.parent = append(t.parent, parent)
			t.sibling = append(t.sibling, at)
			t.children = append(t.children, nil)
			t.key = append(t.key, number(names.keys, key))
			t.kind = append(t.kind, number(names.kinds, kind))
			t.text = append(t.text, text)
			t.idKey = append(t.idKey, key.id != "")
			claimed := a.named[child] != ""
			if live {
				claimed = IsTypedBlock(child.Type) && a.namers[child.ID()] > 0
			}
			t.claimed = append(t.claimed, claimed)
			t.end = append(t.end, 0)
			if parent < 0 {
				t.roots = append(t.roots, block)
			} else {
				t.children[parent] = append(t.children[parent], block)
			}
			read(child, block)
			t.end[block] = len(t.blocks)
		}
	}
	read(root, -1)
	return t
}

// editable reports whether live block i and uploaded block j may be an edit in place: of other
// content, of one type or two textblocks of one text, and neither claimed by a written id.
func (r *readings) editable(i, j int) bool {
	live, next := r.live, r.next
	if live.kind[i] != next.kind[j] || live.key[i] == next.key[j] || live.claimed[i] || next.claimed[j] {
		return false
	}
	return live.blocks[i].Type == next.blocks[j].Type || live.text[i] == next.text[j]
}

// same reports whether live block i kept at uploaded block j is kept unchanged: of one written
// content, which an id:X key is not, since a written id pairs blocks of any content.
func (r *readings) same(i, j int) bool {
	return r.live.key[i] == r.next.key[j] && !r.live.idKey[i]
}

// siblingsOf is the block children of parent, the roots' for -1.
func (t *readingTree) siblingsOf(parent int) []int {
	if parent < 0 {
		return t.roots
	}
	return t.children[parent]
}

// readings is one decision of the stand-ins of an upload over its live document.
type readings struct {
	a          *aligner
	live, next *readingTree
	keys       int
	// forced is the uploaded block each live block is kept at in every best reading, or -1, and
	// forcedBy the same from the upload's side.
	forced, forcedBy []int
	// chosen is, for each live block, the uploaded block one best reading keeps it at, the same
	// reading each time, or -1; standing is whether every reading keeps it there, and every
	// reading with the free order too; and undecided marks the free blocks of a part past its
	// share.
	chosen    []int
	standing  []bool
	undecided []bool
	// refused is each live block of an edit in place whose stand-in the loose pass took away for
	// another candidate (looseRun), which the corpus measurement reads.
	refused []int
	// scope and nextScope are the part that counts each block's pair (parts), and liveOf and
	// nextOf the blocks of each written key on each side, in document order.
	scope, nextScope []int
	liveOf, nextOf   [][]int
	// capped is how many parts the moves path decided within caps (reading_caps.go), and
	// capContents the most contents it capped in one of them; degraded is how many parts it
	// decided whose loose or edited search passed its share, so no block that search judges stands
	// in.
	capped, capContents, degraded int
}

func (a *aligner) newReadings(live, next *Node) *readings {
	names := readingNames{keys: map[blockKey]int{}, kinds: map[string]int{}, texts: map[string]int{}}
	r := &readings{a: a}
	r.live, r.next = a.readReadingTree(live, true, names), a.readReadingTree(next, false, names)
	r.keys = len(names.keys)
	r.forced, r.forcedBy = make([]int, len(r.live.blocks)), make([]int, len(r.next.blocks))
	r.chosen = make([]int, len(r.live.blocks))
	for at := range r.forced {
		r.forced[at], r.chosen[at] = -1, -1
	}
	for at := range r.forcedBy {
		r.forcedBy[at] = -1
	}
	r.standing, r.undecided = make([]bool, len(r.live.blocks)), make([]bool, len(r.live.blocks))
	return r
}

// force keeps the pairs every best reading holds: a content with one free copy on each side,
// first the contents that occur once in each tree, kept with each block below it at its own
// place where its content is the same, a typed block paired by its written id included where its
// content as an upload writes it is, until no such content is left. Every best reading keeps
// them: a reading that left one out keeps one block more unchanged by keeping it, since no other
// block of either side holds its content, and the blocks its container holds take back the pairs
// they lose from the copies those pairs leave free.
func (r *readings) force() {
	live, next := r.live, r.next
	r.liveOf, r.nextOf = make([][]int, r.keys), make([][]int, r.keys)
	liveOf, nextOf := r.liveOf, r.nextOf
	for block, key := range live.key {
		liveOf[key] = append(liveOf[key], block)
	}
	for block, key := range next.key {
		nextOf[key] = append(nextOf[key], block)
	}
	freeLive, freeNext := make([]int, r.keys), make([]int, r.keys)
	var queue []int
	for key := range r.keys {
		freeLive[key], freeNext[key] = len(liveOf[key]), len(nextOf[key])
	}
	keep := func(i, j int) {
		size := live.end[i] - i
		if live.idKey[i] && r.a.written[live.blocks[i]] != r.a.written[next.blocks[j]] {
			size = 1
		} else if next.end[j]-j != size {
			return
		}
		for offset := range size {
			if at, to := r.forced[i+offset], r.forcedBy[j+offset]; !(at < 0 && to < 0 || at == j+offset) {
				return
			}
		}
		for offset := range size {
			if r.forced[i+offset] >= 0 {
				continue
			}
			r.forced[i+offset], r.forcedBy[j+offset] = j+offset, i+offset
			own := live.key[i+offset]
			freeLive[own]--
			freeNext[next.key[j+offset]]--
			if freeLive[own] == 1 && freeNext[own] == 1 {
				queue = append(queue, own)
			}
			if other := next.key[j+offset]; other != own && freeLive[other] == 1 && freeNext[other] == 1 {
				queue = append(queue, other)
			}
		}
	}
	for key := range r.keys {
		if freeLive[key] == 1 && freeNext[key] == 1 {
			queue = append(queue, key)
		}
	}
	free := func(blocks []int, taken []int) int {
		for _, block := range blocks {
			if taken[block] < 0 {
				return block
			}
		}
		return -1
	}
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		if freeLive[key] == 1 && freeNext[key] == 1 {
			keep(free(liveOf[key], r.forced), free(nextOf[key], r.forcedBy))
		}
	}
}

// decide reads the readings of each part of the free blocks and records, for each block, the
// uploaded block one best reading keeps it at, the same reading each time, and whether every
// reading, and every reading with the free order, keeps it there. A part takes an equal share of
// the budget left, the smallest first, and one that passes its share falls back alone.
func (r *readings) decide() {
	for i, j := range r.forced {
		if j >= 0 {
			r.chosen[i], r.standing[i] = j, true
		}
	}
	parts := r.parts()
	slices.SortStableFunc(parts, func(x, y *readingPart) int { return len(x.live) + len(x.next) - len(y.live) - len(y.next) })
	for at, part := range parts {
		if r.sorted(part, r.a.budget/(len(parts)-at)) {
			continue
		}
		if r.cut(part, r.a.budget/(len(parts)-at)) && (len(part.live) == 0 || r.sorted(part, r.a.budget/(len(parts)-at))) {
			continue
		}
		if r.moved(part, r.a.budget/(len(parts)-at)) {
			continue
		}
		strict, loose, edited, ok := r.search(part, r.a.budget/(len(parts)-at))
		if !ok {
			r.a.fellBack = true
			for _, i := range part.live {
				r.undecided[i] = true
			}
			continue
		}
		r.agreeOn(part, strict, loose, edited)
	}
}

// agreeOn records, for each free live block of part, the uploaded block the chosen best reading
// keeps it at, and whether every strict reading keeps it there, and with it every loose reading
// for an unchanged pair, and every edited reading for an edit in place. An edit in place stands
// in only where, in every strict reading, it is in order with every unchanged pair of its parent
// (editInOrder), so the edit moved nothing past it.
func (r *readings) agreeOn(part *readingPart, strict, loose, edited *readingSet) {
	for at, i := range part.live {
		j := strict.chosen[at]
		r.chosen[i] = j
		if j < 0 || r.live.key[i] == r.next.key[j] {
			r.standing[i] = strict.agreed[at] == j && loose.agreed[at] == j
			continue
		}
		r.standing[i] = strict.agreed[at] == j && edited.agreed[at] == j && strict.inOrder[at]
	}
}

// editInOrder reports whether match keeps live block i's edit in place in order with every
// unchanged pair kept under the match of i's parent.
func (r *readings) editInOrder(match []int, i int) bool {
	live, next := r.live, r.next
	j := match[i]
	for _, u := range live.siblingsOf(live.parent[i]) {
		v := match[u]
		if u == i || v < 0 || live.key[u] != next.key[v] || next.parent[v] != next.parent[j] {
			continue
		}
		if (live.sibling[u] < live.sibling[i]) != (next.sibling[v] < next.sibling[j]) {
			return false
		}
	}
	return true
}

// adjacent reports whether match keeps live block i at uploaded block j next to the pair before
// it: i's previous sibling is matched to j's previous sibling.
func (r *readings) adjacent(match []int, i, j int) bool {
	live, next := r.live, r.next
	at, to := live.sibling[i], next.sibling[j]
	if at == 0 || to == 0 {
		return false
	}
	return match[live.siblingsOf(live.parent[i])[at-1]] == next.siblingsOf(next.parent[j])[to-1]
}

// readingSet is the best readings of one part, folded in as a search finds them so that it holds
// none of them whole, whatever their number: their rank, and, in the order of part.live, the
// uploaded block every one of them keeps each free live block at (agreed, readingDisagree where
// two differ, -1 for none). A strict set also holds whether every reading that edits a block keeps
// the edit in order with every unchanged pair of its parent (inOrder); for each anchor candidate
// (search), the uploaded block every reading keeps it at where no longest run that keeps its
// siblings' order leaves it out (fixed, else readingDisagree); and the pairs of the reading the ids
// follow (chosen): among those that carry the most ids (carries), then keep the most pairs
// adjacent, a pair whose live block's previous sibling pairs with its uploaded block's previous
// sibling, the least (less). So where a moved run holds a copy of a repeated block, the copy's id
// moves with the run, and the ids of equal copies do not rotate among them.
type readingSet struct {
	found                   bool
	count                   int
	unchanged, edits, moves int
	agreed                  []int
	inOrder                 []bool
	fixed                   []int
	chosen                  []int
	carried, adjacent       int
}

const readingDisagree = -3

// search is the best readings of part, the forced pairs kept, within share of the budget: strict
// holds them all; loose, where a best reading keeps a block as an edit in place, the readings with
// the free order ranked by blocks kept unchanged and then moves; and edited the readings with the
// free order ranked as strict is. ok is false where the search passed its share. Where no strict
// reading edits a block, both are strict: edited judges only strict's edits, and the loose
// readings, which count no edits, are the matchings of unchanged pairs that keep the most and move
// the fewest, as the strict ones are when none of them edits a block, since an edit left out of a
// reading moves no block its pairs keep.
// The runs of the free order end at the anchor candidates, the blocks of the part's places whose
// content occurs once in each tree, that every strict reading keeps in place.
func (r *readings) search(part *readingPart, share int) (strict, loose, edited *readingSet, ok bool) {
	left := share
	liveCount, nextCount := make([]int, r.keys), make([]int, r.keys)
	for _, key := range r.live.key {
		liveCount[key]++
	}
	for _, key := range r.next.key {
		nextCount[key]++
	}
	var candidates []int
	for i, key := range r.live.key {
		if r.scope[i] == part.id && liveCount[key] == 1 && nextCount[key] == 1 {
			candidates = append(candidates, i)
		}
	}
	strict, ok = r.searchWith(part, nil, candidates, &left)
	if !ok || !strict.found {
		r.a.spend(share - left)
		return nil, nil, nil, false
	}
	if strict.edits == 0 {
		r.a.spend(share - left)
		return strict, strict, strict, true
	}
	anchor, nextAnchor := make([]bool, len(r.live.blocks)), make([]bool, len(r.next.blocks))
	for at, i := range candidates {
		if j := strict.fixed[at]; j >= 0 {
			anchor[i], nextAnchor[j] = true, true
		}
	}
	liveRun, nextRun := readingRuns(r.live, anchor), readingRuns(r.next, nextAnchor)
	edited, ok = r.searchWith(part, &readingFree{liveRun: liveRun, nextRun: nextRun, edits: true}, nil, &left)
	if ok {
		loose, ok = r.searchWith(part, &readingFree{liveRun: liveRun, nextRun: nextRun}, nil, &left)
	}
	r.a.spend(share - left)
	return strict, loose, edited, ok && loose.found && edited.found
}

// readingFree is where an edit pair crosses any other pair at no cost: one run of a parent's
// children between unique blocks every strict reading keeps in place, each block's run counted by
// those blocks before it among its siblings. With edits the readings rank as strict ones do, and
// an edit pair across two runs stays pinned (edited); without, they rank by blocks kept unchanged
// and then moves, and an edit pair across two runs counts as a move as any other pair (loose).
type readingFree struct {
	liveRun, nextRun []int
	edits            bool
}

// readingRuns is, for each block of a tree, how many blocks marked in anchor stand before it among
// its siblings.
func readingRuns(tree *readingTree, anchor []bool) []int {
	runs := make([]int, len(tree.blocks))
	for _, siblings := range append([][]int{tree.roots}, tree.children...) {
		before := 0
		for _, block := range siblings {
			runs[block] = before
			if anchor[block] {
				before++
			}
		}
	}
	return runs
}

// readingSearch is one search of one part's readings, which prunes on the ranking's first term,
// the blocks kept unchanged, within left of its share of the budget: each step is charged one, the
// decided blocks it passes and the blocks of the candidates it compares, and each leaf its part's
// blocks and the entries its moves read. pairable is the sum over the keys of the
// smaller of the undecided live blocks and the free uploaded blocks of the key, which bounds what
// the undecided blocks can still keep unchanged. set folds in its best readings (readingSet), and, for the
// strict readings, fixed marks the pairs of a leaf that every longest run keeps (moves).
type readingSearch struct {
	r                  *readings
	part               *readingPart
	order              *readingFree
	match, inverse     []int
	changed            []bool
	liveLeft, nextFree []int
	pairable           int
	set                readingSet
	candidates         []int
	fixed              []bool
	left               *int
	spent              bool
	// took is the offsets below the blocks a step keeps unchanged that the step took, a stack
	// each step pushes onto and pops, so the search allocates nothing per step.
	took []int
	// groups is the live blocks of the part's scope under each live parent, in document order, and
	// keeping the buffers moves reads them with, so that a leaf reads the scope alone and
	// allocates nothing once they have grown.
	groups  [][]int
	keeping readingKeeping
	// pooled is the childless live blocks the edited search leaves to their runs' pools (pooling),
	// a stack as took is, and pooledAs what a leaf's pools give each (pool), readingUndecided for
	// a block no pool holds.
	pooled   []int
	pooledAs []int
	pool     readingPool
}

const readingUndecided = -2

// searchWith is the best readings of part with the order order names, nil for the strict one,
// which also reads the anchor candidates (search), within left of the budget, and false where the
// search passed it.
func (r *readings) searchWith(part *readingPart, order *readingFree, candidates []int, left *int) (*readingSet, bool) {
	s := &readingSearch{
		r: r, part: part, order: order, left: left, candidates: candidates,
		match: make([]int, len(r.live.blocks)), inverse: make([]int, len(r.next.blocks)),
		changed:  make([]bool, len(r.live.blocks)),
		liveLeft: make([]int, r.keys), nextFree: make([]int, r.keys),
		set: readingSet{unchanged: -1, edits: -1, agreed: make([]int, len(part.live))},
	}
	if order == nil {
		s.set.inOrder, s.set.chosen = make([]bool, len(part.live)), make([]int, len(part.live))
		s.set.fixed, s.fixed = make([]int, len(candidates)), make([]bool, len(r.live.blocks))
	}
	if order != nil && order.edits {
		s.pooledAs = make([]int, len(r.live.blocks))
		for at := range s.pooledAs {
			s.pooledAs[at] = readingUndecided
		}
	}
	groupOf := map[int]int{}
	for i, j := range r.forced {
		s.match[i] = j
		if r.scope[i] != part.id {
			continue
		}
		at, known := groupOf[r.live.parent[i]]
		if !known {
			at = len(s.groups)
			groupOf[r.live.parent[i]] = at
			s.groups = append(s.groups, nil)
		}
		s.groups[at] = append(s.groups[at], i)
	}
	for _, i := range part.live {
		s.match[i] = readingUndecided
		s.count(r.live.key[i], 1, false)
	}
	copy(s.inverse, r.forcedBy)
	for _, j := range part.next {
		s.count(r.next.key[j], 1, true)
	}
	s.visit(0, 0, 0, 0)
	if s.spent {
		return nil, false
	}
	return &s.set, true
}

// spend charges units to the search's share, answering false once it is spent.
func (s *readingSearch) spend(units int) bool {
	if units > *s.left {
		s.spent = true
		return false
	}
	*s.left -= units
	return true
}

// count changes by delta the undecided live blocks of key, or with next the free uploaded ones,
// keeping pairable.
func (s *readingSearch) count(key, delta int, next bool) {
	s.pairable -= min(s.liveLeft[key], s.nextFree[key])
	if next {
		s.nextFree[key] += delta
	} else {
		s.liveLeft[key] += delta
	}
	s.pairable += min(s.liveLeft[key], s.nextFree[key])
}

func (s *readingSearch) take(i, j int, changed bool) {
	live, next := s.r.live, s.r.next
	s.match[i], s.changed[i], s.inverse[j] = j, changed, i
	s.count(live.key[i], -1, false)
	s.count(next.key[j], -1, true)
}

func (s *readingSearch) drop(i, j int) {
	live, next := s.r.live, s.r.next
	s.match[i], s.changed[i], s.inverse[j] = readingUndecided, false, -1
	s.count(live.key[i], 1, false)
	s.count(next.key[j], 1, true)
}

// visit decides free block at and the ones after it in document order: kept unchanged, with each
// of its descendants at its own place; kept as an edit in place under its parent's match; or not
// kept. away counts the unchanged pairs kept so far under another parent's match, each a move of
// every reading that extends them, so a search that can at most tie the best's blocks kept
// unchanged and already holds more moves than it stops; one with as many may tie it and goes on. A search that counts no edits reads no edit of a block without children: leaving such an
// edit out keeps as many blocks unchanged and moves none, since the pair is left out of its run or
// is one of the pairs its moves count, so every unchanged pair such a reading keeps, a reading
// without the edit keeps as well.
func (s *readingSearch) visit(at, unchanged, edits, away int) {
	if s.spent {
		return
	}
	free := s.part.live
	from := at
	for at < len(free) && s.match[free[at]] != readingUndecided {
		at++
	}
	if !s.spend(at - from) {
		return
	}
	if at == len(free) {
		s.leaf(unchanged, edits)
		return
	}
	if !s.spend(1) {
		return
	}
	if unchanged+s.pairable < s.set.unchanged || unchanged+s.pairable == s.set.unchanged && s.set.found && away > s.set.moves {
		return
	}
	if unchanged+s.pairable == s.set.unchanged && s.set.found && !s.r.a.exhaustive {
		moves, reads, valid := s.r.moves(s.groups, s.match, s.changed, s.order, nil, true, &s.keeping)
		if !s.spend(reads) || !valid || moves > s.set.moves {
			return
		}
		if moves == s.set.moves && s.ranksEdits() && edits+len(free)-at+len(s.pooled) < s.set.edits {
			return
		}
	}
	live, next := s.r.live, s.r.next
	i := free[at]
	size := live.end[i] - i
	if !live.idKey[i] {
		if !s.spend(len(s.r.nextOf[live.key[i]]) * size) {
			return
		}
		for _, j := range s.r.nextOf[live.key[i]] {
			if next.end[j]-j != size || s.inverse[j] >= 0 {
				continue
			}
			fits, taken := true, 0
			for offset := range size {
				held, to := s.match[i+offset], s.inverse[j+offset]
				switch {
				case held == readingUndecided && to < 0:
				case held == j+offset:
					taken++
				default:
					fits = false
				}
			}
			if !fits {
				continue
			}
			moved := 0
			if parent := live.parent[i]; s.r.scope[i] == s.part.id && (parent < 0 && next.parent[j] >= 0 || parent >= 0 && s.match[parent] != readingUndecided && next.parent[j] != s.match[parent]) {
				moved = 1
			}
			mark := len(s.took)
			for offset := range size {
				if s.match[i+offset] == readingUndecided {
					s.take(i+offset, j+offset, false)
					s.took = append(s.took, offset)
				}
			}
			s.visit(at+1, unchanged+len(s.took)-mark, edits, away+moved)
			for _, offset := range s.took[mark:] {
				s.drop(i+offset, j+offset)
			}
			s.took = s.took[:mark]
		}
	}
	var siblings []int
	switch parent := live.parent[i]; {
	case !s.ranksEdits() && len(live.children[i]) == 0:
	case parent < 0:
		siblings = next.roots
	case s.match[parent] >= 0:
		siblings = next.children[s.match[parent]]
	}
	if !s.spend(len(siblings)) {
		return
	}
	// The loose search reads a container left out before it is edited, so the readings that keep
	// nothing below an edit, which it does not fold (keepsBelowEachEdit), find their rank first;
	// and the edited search reads a childless block left out before it pins its edit across runs,
	// which costs a move that leaving it out saves, so the bounds have the better reading first.
	pooling := s.order != nil && s.order.edits && len(live.children[i]) == 0 && !s.r.a.exhaustive
	leftOutFirst := s.order != nil && (!s.order.edits || len(live.children[i]) == 0)
	for phase := range 2 {
		if (phase == 0) != leftOutFirst {
			for _, j := range siblings {
				if s.inverse[j] >= 0 || !s.r.editable(i, j) || !s.ranksEdits() && len(live.children[i]) == 0 {
					continue
				}
				if pooling && len(next.children[j]) == 0 && s.order.liveRun[i] == s.order.nextRun[j] {
					continue
				}
				if fits, ok := s.pinFits(i, j); !ok {
					return
				} else if !fits {
					continue
				}
				s.take(i, j, true)
				s.visit(at+1, unchanged, edits+1, away)
				s.drop(i, j)
			}
			continue
		}
		s.match[i] = -1
		s.count(live.key[i], -1, false)
		if pooling {
			s.pooled = append(s.pooled, i)
		}
		s.visit(at+1, unchanged, edits, away)
		if pooling {
			s.pooled = s.pooled[:len(s.pooled)-1]
		}
		s.count(live.key[i], 1, false)
		s.match[i] = readingUndecided
	}
}

// pinFits reports whether keeping live i as an edit in place at uploaded j keeps every pinned edit
// of i's parent in order (fitting): an edit moves pins, the strict readings pin every edit and the
// edited ones every edit across a run, so where j stands before the uploaded block of a pinned
// edit of an earlier sibling, no reading that extends the search's is one. ok is false where the
// share runs out; the earlier siblings are charged one each.
func (s *readingSearch) pinFits(i, j int) (fits, ok bool) {
	pinned := func(u, v int) bool {
		return s.order == nil || s.order.edits && s.order.liveRun[u] != s.order.nextRun[v]
	}
	if !pinned(i, j) {
		return true, true
	}
	live, next := s.r.live, s.r.next
	before := live.siblingsOf(live.parent[i])[:live.sibling[i]]
	if !s.spend(len(before)) {
		return false, false
	}
	for _, u := range before {
		if v := s.match[u]; v >= 0 && s.changed[u] && next.parent[v] == next.parent[j] && pinned(u, v) && next.sibling[v] > next.sibling[j] {
			return false, true
		}
	}
	return true, true
}

// ranksEdits reports whether the search ranks its readings by their edits in place after their
// moves, as every search does but the loose one.
func (s *readingSearch) ranksEdits() bool {
	return s.order == nil || s.order.edits
}

// The pools of the edited search. With the free order, an edit pair of two childless blocks in
// one run under one matched parent pair crosses any other pair at no move (moves), and changes
// neither the blocks kept unchanged nor any other pair's moves, so the edited readings that
// extend a leaf's other pairs are the leaf with every set of such pairs among its blocks left
// free, ranked by their number alone. Its best ones are therefore exactly the leaf with each
// maximum matching of the bipartite graph of those pairs: pooled live blocks against free childless
// uploaded blocks of their run that each may be edited in place with (editable). The search reads
// that graph at the leaf instead of a leaf for each pairing, and folds each pooled block at the
// uploaded block every maximum matching gives it: a block that one maximum matching pairs with y
// keeps y in every one exactly where no maximum matching of the graph less that edge exists, that
// is where neither it nor an unmatched live block reaches an unmatched uploaded block by an
// alternating path once the edge is gone; a block one maximum matching leaves unpaired is unpaired
// in every one exactly where it has no pair, since an edge to a matched uploaded block would trade
// that block's partner for it.

// readingPool is the buffers a leaf's pools are read in: each pooled block's candidates (edges),
// the uploaded blocks among them and their indexes (columns, columnOf), and the matching both ways.
type readingPool struct {
	edges              [][]int
	columns            []int
	columnOf           map[int]int
	rowMatch, colMatch []int
	seen               []int
	stamp              int
}

// poolEdits reads the pools of the leaf the search holds: it answers the size of their maximum
// matching, and records in pooledAs the uploaded block every maximum matching gives each pooled
// block, -1 where it has no pair and readingDisagree where two differ. Each read is charged before
// it is made, and it answers false where the share runs out.
func (s *readingSearch) poolEdits() (int, bool) {
	r, p := s.r, &s.pool
	live, next := r.live, r.next
	if p.columnOf == nil {
		p.columnOf = map[int]int{}
	}
	clear(p.columnOf)
	p.columns = p.columns[:0]
	for len(p.edges) < len(s.pooled) {
		p.edges = append(p.edges, nil)
	}
	edges := 0
	for row, i := range s.pooled {
		p.edges[row] = p.edges[row][:0]
		var siblings []int
		switch parent := live.parent[i]; {
		case parent < 0:
			siblings = next.roots
		case s.match[parent] >= 0:
			siblings = next.children[s.match[parent]]
		}
		if !s.spend(len(siblings)) {
			return 0, false
		}
		for _, j := range siblings {
			if s.inverse[j] >= 0 || len(next.children[j]) > 0 || s.order.nextRun[j] != s.order.liveRun[i] || !r.editable(i, j) {
				continue
			}
			column, known := p.columnOf[j]
			if !known {
				column = len(p.columns)
				p.columnOf[j] = column
				p.columns = append(p.columns, j)
			}
			p.edges[row] = append(p.edges[row], column)
			edges++
		}
	}
	rows := len(s.pooled)
	// A maximum matching by augmenting paths, then for each matched pair one search for a matching
	// as large without it, each reading every edge once.
	if !s.spend((rows + 1) * (rows + len(p.columns) + edges + 1) * (rows + 1)) {
		return 0, false
	}
	p.rowMatch, p.colMatch = readingBuffer(p.rowMatch, rows), readingBuffer(p.colMatch, len(p.columns))
	for at := range p.rowMatch {
		p.rowMatch[at] = -1
	}
	for at := range p.colMatch {
		p.colMatch[at] = -1
	}
	p.seen = readingBuffer(p.seen, len(p.columns))
	clear(p.seen)
	p.stamp = 0
	size := 0
	for row := range rows {
		p.stamp++
		if p.augment(row, -1, -1) {
			size++
		}
	}
	rowSaved, colSaved := slices.Clone(p.rowMatch), slices.Clone(p.colMatch)
	for row, i := range s.pooled {
		column := rowSaved[row]
		switch {
		case column < 0 && len(p.edges[row]) == 0:
			s.pooledAs[i] = -1
		case column < 0:
			s.pooledAs[i] = readingDisagree
		default:
			copy(p.rowMatch, rowSaved)
			copy(p.colMatch, colSaved)
			p.rowMatch[row], p.colMatch[column] = -1, -1
			traded := false
			for from := range rows {
				if p.rowMatch[from] >= 0 {
					continue
				}
				p.stamp++
				if p.augment(from, row, column) {
					traded = true
					break
				}
			}
			if traded {
				s.pooledAs[i] = readingDisagree
			} else {
				s.pooledAs[i] = p.columns[column]
			}
		}
	}
	return size, true
}

// augment looks for an alternating path from row to an unmatched column, the edge of banned row
// and column left out (-1 for none), and takes it where it finds one. Each column is read once
// for each stamp.
func (p *readingPool) augment(row, bannedRow, bannedColumn int) bool {
	for _, column := range p.edges[row] {
		if row == bannedRow && column == bannedColumn || p.seen[column] == p.stamp {
			continue
		}
		p.seen[column] = p.stamp
		if held := p.colMatch[column]; held < 0 || p.augment(held, bannedRow, bannedColumn) {
			p.rowMatch[row], p.colMatch[column] = column, row
			return true
		}
	}
	return false
}

// keepsBelowEachEdit reports whether each container the loose reading the search holds edits in
// place keeps a block below it unchanged at a block below its uploaded one. A loose reading that
// edits a container keeping none drops nothing by leaving that edit and the edits below it out:
// the blocks kept unchanged are the same, and so are the moves, since a block below it kept
// unchanged elsewhere moves either way and an edit counts no block. That reading is a loose reading
// the search reads too, ranked at least as high, and its unchanged pairs are the same, which are
// all the loose readings decide; so the search folds only the readings that keep below each edit.
// It is charged the blocks it reads.
func (s *readingSearch) keepsBelowEachEdit() bool {
	live, next := s.r.live, s.r.next
	for _, i := range s.part.live {
		j := s.match[i]
		if j < 0 || !s.changed[i] || live.end[i] == i+1 {
			continue
		}
		if !s.spend(live.end[i] - i) {
			return false
		}
		kept := false
		for block := i + 1; block < live.end[i] && !kept; block++ {
			to := s.match[block]
			kept = to > j && to < next.end[j] && !s.changed[block]
		}
		if !kept {
			return false
		}
	}
	return true
}

// leaf folds the reading the search holds into its set where it ranks at least as high: a reading
// that ranks above them all replaces the set's readings, and one below them is dropped.
func (s *readingSearch) leaf(unchanged, edits int) {
	set := &s.set
	if unchanged < set.unchanged {
		return
	}
	if !s.spend(len(s.part.live) + len(s.candidates)) {
		return
	}
	for _, i := range s.candidates {
		s.fixed[i] = false
	}
	if s.order != nil && !s.order.edits && !s.r.a.exhaustive && !s.keepsBelowEachEdit() {
		return
	}
	moves, reads, valid := s.r.moves(s.groups, s.match, s.changed, s.order, s.fixed, false, &s.keeping)
	if !s.spend(reads) || !valid {
		return
	}
	if len(s.pooled) > 0 {
		pooled, ok := s.poolEdits()
		if !ok {
			return
		}
		defer func() {
			for _, i := range s.pooled {
				s.pooledAs[i] = readingUndecided
			}
		}()
		edits += pooled
	}
	switch {
	case !set.found || unchanged > set.unchanged || moves < set.moves || moves == set.moves && s.ranksEdits() && edits > set.edits:
		set.found, set.count = true, 0
		set.unchanged, set.edits, set.moves = unchanged, edits, moves
	case moves > set.moves || s.ranksEdits() && edits < set.edits:
		return
	}
	s.fold()
}

// fold adds the reading the search holds to its set (readingSet), which holds an equal rank.
func (s *readingSearch) fold() {
	r, set := s.r, &s.set
	first := set.count == 0
	set.count++
	for at, i := range s.part.live {
		j := s.match[i]
		if s.pooledAs != nil && s.pooledAs[i] != readingUndecided {
			j = s.pooledAs[i]
		}
		if first {
			set.agreed[at] = j
		} else if set.agreed[at] != j {
			set.agreed[at] = readingDisagree
		}
	}
	if s.order != nil {
		return
	}
	if !s.spend(2*len(s.part.live) + len(s.candidates)) {
		return
	}
	for at, i := range s.part.live {
		if first {
			set.inOrder[at] = true
		}
		if !s.changed[i] || !set.inOrder[at] || set.agreed[at] == readingDisagree {
			continue
		}
		if !s.spend(len(r.live.siblingsOf(r.live.parent[i]))) {
			return
		}
		set.inOrder[at] = r.editInOrder(s.match, i)
	}
	for at, i := range s.candidates {
		j := s.match[i]
		if j < 0 || !s.fixed[i] {
			j = readingDisagree
		}
		if first {
			set.fixed[at] = j
		} else if set.fixed[at] != j {
			set.fixed[at] = readingDisagree
		}
	}
	carried, adjacent := 0, 0
	for _, i := range s.part.live {
		j := s.match[i]
		if j < 0 {
			continue
		}
		if r.carries(i, j) {
			carried++
		}
		if r.adjacent(s.match, i, j) {
			adjacent++
		}
	}
	if !first && (carried < set.carried || carried == set.carried && adjacent < set.adjacent) {
		return
	}
	if !s.spend(len(s.part.live)) {
		return
	}
	if !first && carried == set.carried && adjacent == set.adjacent && !s.less(set.chosen) {
		return
	}
	set.carried, set.adjacent = carried, adjacent
	for at, i := range s.part.live {
		set.chosen[at] = s.match[i]
	}
}

// less reports whether the reading the search holds is less than chosen: its uploaded partners,
// read over the part's live blocks in document order, form the lesser sequence, a block kept
// nowhere counting after every uploaded block.
func (s *readingSearch) less(chosen []int) bool {
	rank := func(j int) int {
		if j < 0 {
			return len(s.r.next.blocks)
		}
		return j
	}
	for at, i := range s.part.live {
		if a, b := rank(s.match[i]), rank(chosen[at]); a != b {
			return a < b
		}
	}
	return false
}

// moves counts a reading's moves over the pairs of the live blocks of groups, each group the
// blocks of one scope under one live parent, answering whether the reading's edits in place keep
// their order. Where order names the runs, an edit pair whose two blocks lie in one run crosses
// anything there at no cost: it is left out of the run, so moves count among the other pairs, and
// an edit pair across two runs stays pinned, or, where the order counts no edits, counts as a move
// as any other pair. With fixed it marks each live block of a pair that every longest run keeps,
// so no reading of this matching counts it as moved. With partial, it reads the pairs of a reading
// the search has decided in part, leaving out each pair whose live parent is still undecided, as a
// forced pair below a free container is: so it answers the moves of the decided pairs alone, which
// no reading that decides more of them has fewer of, since a pair added to a parent's pairs
// lengthens their longest run by one at most, and one kept under another parent's match is a move.
// It reads with the buffers of keeping, and answers the entries its loops read (reads), which its
// caller charges.
func (r *readings) moves(groups [][]int, match []int, changed []bool, order *readingFree, fixed []bool, partial bool, keeping *readingKeeping) (moves, reads int, valid bool) {
	live, next := r.live, r.next
	k := keeping
	for _, group := range groups {
		reads += len(group)
		k.places, k.lives, k.pinned = k.places[:0], k.lives[:0], k.pinned[:0]
		for _, i := range group {
			j := match[i]
			if j < 0 {
				continue
			}
			parent, want := live.parent[i], -1
			if parent >= 0 {
				if partial && match[parent] == readingUndecided {
					continue
				}
				if want = match[parent]; want < 0 {
					want = -3
				}
			}
			if next.parent[j] != want {
				if changed[i] {
					return 0, reads, false
				}
				moves++
				continue
			}
			if order != nil && changed[i] && order.liveRun[i] == order.nextRun[j] {
				continue
			}
			k.places, k.lives, k.pinned = append(k.places, next.sibling[j]), append(k.lives, i), append(k.pinned, changed[i] && (order == nil || order.edits))
		}
		reads += 2 * len(k.places)
		if !k.fitting() {
			return 0, reads, false
		}
		longest := k.longest()
		reads += len(k.fits)
		moves += len(k.places) - longest
		if fixed != nil {
			reads += 3 * len(k.fits)
			k.markInEvery(longest, fixed)
		}
	}
	return moves, reads, true
}

// readingKeeping is one parent's pairs of a reading, places the uploaded siblings each keeps its
// live block (lives) at and pinned the edits in place that every run must hold, with the buffers
// the runs of those places are read in.
type readingKeeping struct {
	places, lives                            []int
	pinned                                   []bool
	pins, fits, run, ending, starting, onRun []int
}

// fitting records in fits each entry of places that keeps order with every pinned entry: a pinned
// one, or one after the last pin's place before it and before the next pin's. It answers false
// where the pinned entries are not themselves increasing.
func (k *readingKeeping) fitting() bool {
	k.pins, k.fits = k.pins[:0], k.fits[:0]
	for at, pin := range k.pinned {
		if pin {
			if len(k.pins) > 0 && k.places[k.pins[len(k.pins)-1]] > k.places[at] {
				return false
			}
			k.pins = append(k.pins, at)
		}
	}
	next := 0
	for at, place := range k.places {
		for next < len(k.pins) && k.pins[next] < at {
			next++
		}
		if !k.pinned[at] && (next > 0 && k.places[k.pins[next-1]] > place || next < len(k.pins) && k.places[k.pins[next]] < place) {
			continue
		}
		k.fits = append(k.fits, at)
	}
	return true
}

// longest is the length of the longest increasing run of places that holds every pinned entry,
// read over fits, recording in ending the length of the longest such run that ends at each
// fitting entry. Every fitting entry keeps order with every pin, so a longest run of them holds
// every pin.
func (k *readingKeeping) longest() int {
	k.run = k.run[:0]
	k.ending = readingBuffer(k.ending, len(k.places))
	for _, at := range k.fits {
		length, _ := slices.BinarySearch(k.run, k.places[at])
		if length == len(k.run) {
			k.run = append(k.run, k.places[at])
		} else {
			k.run[length] = k.places[at]
		}
		k.ending[at] = length + 1
	}
	return len(k.run)
}

// markInEvery marks in fixed the live block of each entry that every longest run holding every
// pinned entry holds, longest long (longest): an entry on some longest run, at a length from the
// run's start that no other entry on a longest run holds.
func (k *readingKeeping) markInEvery(longest int, fixed []bool) {
	k.run = k.run[:0]
	k.starting = readingBuffer(k.starting, len(k.places))
	for index := len(k.fits) - 1; index >= 0; index-- {
		at := k.fits[index]
		length, _ := slices.BinarySearch(k.run, -k.places[at])
		if length == len(k.run) {
			k.run = append(k.run, -k.places[at])
		} else {
			k.run[length] = -k.places[at]
		}
		k.starting[at] = length + 1
	}
	k.onRun = readingBuffer(k.onRun, longest+1)
	clear(k.onRun)
	for _, at := range k.fits {
		if k.ending[at]+k.starting[at]-1 == longest {
			k.onRun[k.ending[at]]++
		}
	}
	for _, at := range k.fits {
		if k.ending[at]+k.starting[at]-1 == longest && k.onRun[k.ending[at]] == 1 {
			fixed[k.lives[at]] = true
		}
	}
}

// readingBuffer is buffer at length n, reusing its array where it holds n.
func readingBuffer(buffer []int, n int) []int {
	if cap(buffer) < n {
		return make([]int, n)
	}
	return buffer[:n]
}

// apply records the decision on the pairs: each live block pairs with the uploaded block the
// chosen reading keeps it at, standing in where every reading, and every reading with the free
// order, keeps it there, and carrying its id there where carries says. A block the chosen reading
// keeps nowhere, and each free block of a part past its share, pairs with nothing. Then a block
// whose whole content occurs once in each tree, the values outside the schema included, carries
// its id to the block of that content, at any budget and wherever the reading keeps it, so an
// upload that moves a block without change keeps its id where no other block of either text has
// its content; its comment still follows the readings, which compare what an upload can write,
// and the block of that content takes no other id. So no id is carried twice, and a changed leaf,
// a changed typed block and a container whose own attributes changed take a fresh id.
func (r *readings) apply() {
	live, next, pairs := r.live, r.next, r.a.pairs
	for i, j := range r.chosen {
		if j < 0 || r.undecided[i] {
			continue
		}
		pair := alignedPair{next: next.blocks[j], standsIn: r.standing[i]}
		if r.carries(i, j) {
			pair.carry = pair.next
		}
		pairs[live.blocks[i]] = pair
	}
	type seen struct{ live, next, at int }
	counts := map[int]seen{}
	for i, block := range live.blocks {
		count := counts[r.a.classes[block]]
		count.live, count.at = count.live+1, i
		counts[r.a.classes[block]] = count
	}
	for _, block := range next.blocks {
		count := counts[r.a.classes[block]]
		count.next++
		counts[r.a.classes[block]] = count
	}
	carriedBy := make(map[*Node]*Node, len(pairs))
	for held, pair := range pairs {
		if pair.carry != nil {
			carriedBy[pair.carry] = held
		}
	}
	for _, uploaded := range next.blocks {
		count := counts[r.a.classes[uploaded]]
		if count.live != 1 || count.next != 1 {
			continue
		}
		held := live.blocks[count.at]
		if other := carriedBy[uploaded]; other != nil && other != held {
			pair := pairs[other]
			pair.carry = nil
			pairs[other] = pair
		}
		pair, paired := pairs[held]
		if !paired {
			pair.next = uploaded
		}
		pair.carry = uploaded
		pairs[held] = pair
	}
}

// carries reports whether live block i, kept at uploaded block j, carries its id there: the two
// hold one whole content, the values outside the schema included (classes), or are an untyped
// container whose own attributes, those values included, the edit in place leaves as they were
// (sameContainerAttrs). A value no markdown writes that the upload drops changes the stored
// block, though the readings, which compare what an upload can write, keep it.
func (r *readings) carries(i, j int) bool {
	held, uploaded := r.live.blocks[i], r.next.blocks[j]
	return r.a.classes[held] == r.a.classes[uploaded] || isUntypedContainer(held.Type) && sameContainerAttrs(uploaded, held)
}
