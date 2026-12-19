package pmdoc

import (
	"math"
	"slices"
)

// pairKind is the rule of the alignment that paired two blocks (alignUpload).
type pairKind uint8

const (
	// pairUnique pairs the two blocks of a key that occurs once in each tree, an id:X key
	// included, wherever they stand: an anchor or a move.
	pairUnique pairKind = iota + 1
	// pairGapUnique pairs the two blocks of a key that occurs once on each side of a gap and that
	// the gap's longest common subsequence keeps: a gap anchor.
	pairGapUnique
	// pairRepeated pairs two blocks of one repeated key: a sub-gap's common ends or its longest
	// common subsequence.
	pairRepeated
	// pairChanged pairs two changed blocks of a run: of one kind, which the run rule keeps at
	// their place, or of any kinds, which stand in by the run's second rule alone.
	pairChanged
)

// alignedPair is the uploaded block a live block pairs with, by which rule, whether it stands in
// for the live block in an upload's anchor rule (StandInBlocks), and whether it carries the live
// block's id (carryBlockIDs).
type alignedPair struct {
	next     *Node
	kind     pairKind
	standsIn bool
	carries  bool
}

// blockAlignment is the one alignment of an upload with the live document that the id carry and
// the stand-ins read (alignUpload). pairs is keyed by the block of the compared live tree. classes
// is the content class of each node of both trees, one class for each content. reads counts the
// equality reads the alignment made, charged the work its walks were charged within the budget,
// and fellBack whether a step took its path past the budget.
type blockAlignment struct {
	pairs    map[*Node]alignedPair
	classes  map[*Node]int
	reads    int
	charged  int
	fellBack bool
}

// alignBudget is the work one upload's alignment may spend on its walks (walkCharge, summed), past
// which each later step pairs without a walk. Walks charged up to it take about 30 ms on one core,
// so an upload, which aligns twice (the carry and the stand-ins), spends at most about 60 ms more
// than a pass over its blocks, where a reupload of a large document takes 0.2 to 2 s; and no
// upload of a version over the one before it, over 2,620 such pairs of 35 documents at the mix of
// sizes production holds open, was charged more than 78,234, under 0.5% of it.
const alignBudget = 1 << 24

// alignUpload aligns next, an upload's tree as parsed, with live, the live document as the upload
// writes it (StripAnchorMarks); written is the id the upload's markdown names for each block, by
// path (writtenBlockIDs). It reads ids only through written and through the live blocks' own, so
// the carry, which runs before any id is given, and the stand-ins, which run on the tree the
// carry and the stamp left, get the same alignment.
//
// The keys. Each node of both trees gets a content class from the leaves up: its type, text,
// attributes (a block's id and a typed block's server state left out, as unchangedNode leaves
// them out), marks with their attributes, its children's classes, and for a typed node an id
// term - on the upload's side the id its markdown names, on the live side its id where some
// uploaded block names that id - so two blocks share a class where unchangedNode holds them
// equal. A block's key is its class, but for a typed block of the upload naming X where exactly
// one uploaded block names X and exactly one live block, a typed block of its type, holds X: both
// take the key id:X. An uploaded typed block naming an id that fails that test keeps its class,
// so it pairs only with a live block holding that id and the same content: its written id
// decides, and the run rules leave it out.
//
// The pairs. A key that occurs once in each tree pairs its two blocks wherever they stand. Then,
// from the two roots down and for each pair made, the children of the two parents align
// (alignChildren): the unique pairs that the longest common subsequence of all their keys keeps
// are anchors, and each gap between two anchors is aligned by the same step once more with
// uniqueness counted inside the gap (alignGap), then by its common ends and the longest common
// subsequence of its keys (alignSubGap), and last by the run rules, which keep a changed block of
// one kind at its place as updateChildren does and stand in a block changed in place where no
// other could stand there (runRule).
//
// The cost. The walks share one budget (alignBudget). Past it, a step pairs without a walk: the
// anchors of a child list and of a gap are the longest increasing subsequence of its unique pairs
// (increasingPlaces), and a sub-gap pairs its common ends and passes its middle to the run rule
// without the blocks of keys on both sides of it, which take fresh ids. Unique pairs need no walk.
func alignUpload(live, next *Node, written map[string]string) *blockAlignment {
	return alignUploadWithin(live, next, written, alignBudget)
}

// alignUploadWithin is alignUpload with budget in place of alignBudget.
func alignUploadWithin(live, next *Node, written map[string]string, budget int) *blockAlignment {
	a := &aligner{
		budget:  budget,
		named:   map[*Node]string{},
		namerOf: map[string]*Node{},
		namers:  map[string]int{},
		holders: map[string][]*Node{},
		classes: map[*Node]int{},
		buckets: map[uint64][]classRep{},
		keys:    map[*Node]blockKey{},
		parent:  map[*Node]*Node{},
		index:   map[*Node]int{},
		unique:  map[*Node]*Node{},
		pairs:   map[*Node]alignedPair{},
		keyIDs:  map[blockKey]int{},
	}
	a.readNamed(next, "", written)
	a.readHolders(live)
	a.classify(live, true)
	a.classify(next, false)
	a.readKeys(live, next)
	a.queue = append(a.queue, queuedPair{live: live, next: next, carries: true})
	for len(a.queue) > 0 {
		pair := a.queue[0]
		a.queue = a.queue[1:]
		a.alignChildren(pair.live, pair.next, pair.carries)
	}
	return &blockAlignment{pairs: a.pairs, classes: a.classes, reads: a.reads, charged: a.charged, fellBack: a.fellBack}
}

// aligner is one run of alignUpload.
type aligner struct {
	// named is each uploaded block whose markdown names an id, namerOf the block naming each id
	// and namers how many name it; holders is the live blocks holding each id.
	named   map[*Node]string
	namerOf map[string]*Node
	namers  map[string]int
	holders map[string][]*Node
	// classes is each node's content class, buckets the first node of each class by hash.
	classes map[*Node]int
	buckets map[uint64][]classRep
	entries []attrEntry
	reads   int
	// keys is each block's key.
	keys map[*Node]blockKey
	// parent and index place each block of both trees among its parent's block children.
	parent map[*Node]*Node
	index  map[*Node]int
	// unique is, for each block of a unique pair, the block it pairs with, in both directions.
	unique map[*Node]*Node
	pairs  map[*Node]alignedPair
	queue  []queuedPair
	// keyIDs numbers the keys, so a subsequence compares numbers.
	keyIDs map[blockKey]int
	// budget is the work left for the walks, charged what they were charged and fellBack whether
	// a step went past the budget, which leaves none.
	budget   int
	charged  int
	fellBack bool
}

// queuedPair is a pair whose children are still to align, and whether the pairs found among them
// carry ids.
type queuedPair struct {
	live, next *Node
	carries    bool
}

// classRep is the first node of one class among the nodes of one hash, with its id term.
type classRep struct {
	node  *Node
	term  string
	class int
}

// blockKey is a block's key: its content class, or for an id:X block, X.
type blockKey struct {
	class int
	id    string
}

// anchorPlace is a pair of blocks by their indexes in two runs.
type anchorPlace struct{ next, live int }

func (a *aligner) readNamed(node *Node, path string, written map[string]string) {
	for index, child := range blockChildren(node) {
		key := blockPathKey(path, index)
		if id, names := written[key]; names && IsTypedBlock(child.Type) {
			a.named[child] = id
			a.namerOf[id] = child
			a.namers[id]++
		}
		a.readNamed(child, key, written)
	}
}

func (a *aligner) readHolders(node *Node) {
	for _, child := range blockChildren(node) {
		if id, holds := storedBlockID(child); holds {
			a.holders[id] = append(a.holders[id], child)
		}
		a.readHolders(child)
	}
}

// idTerm is the id that is part of a typed node's content: on the upload's side the id its
// markdown names, on the live side its own where an uploaded block names it.
func (a *aligner) idTerm(node *Node, live bool) string {
	if !IsTypedBlock(node.Type) {
		return ""
	}
	if !live {
		return a.named[node]
	}
	if id := node.ID(); a.namers[id] > 0 {
		return id
	}
	return ""
}

// classify gives node and each node under it a content class, from the leaves up, with one
// equality read for each node against the first node of its hash and id term.
func (a *aligner) classify(node *Node, live bool) int {
	for _, child := range node.Children {
		a.classify(child, live)
	}
	term := a.idTerm(node, live)
	hash := hashString(fnvOffset, node.Type)
	hash = hashString(hashByte(hash, 0), node.Text)
	var attrs uint64
	attrs, a.entries = attrsHash(node, a.entries)
	hash = hashUint64(hashByte(hash, 1), attrs)
	for _, mark := range node.Marks {
		hash = hashString(hashByte(hash, 2), mark.Type)
		a.entries = mark.Attrs.appendEntries(a.entries[:0], mark.Type, appendAttrs)
		var marked uint64
		for _, entry := range a.entries {
			marked += attrValueHash(entry.name, entry.value)
		}
		hash = hashUint64(hash, marked)
	}
	hash = hashString(hashByte(hash, 3), term)
	for _, child := range node.Children {
		hash = hashUint64(hashByte(hash, 4), uint64(a.classes[child]))
	}
	for _, rep := range a.buckets[hash] {
		if a.sameContent(node, rep.node, term, rep.term) {
			a.classes[node] = rep.class
			return rep.class
		}
	}
	class := len(a.classes) + 1
	a.buckets[hash] = append(a.buckets[hash], classRep{node: node, term: term, class: class})
	a.classes[node] = class
	return class
}

// sameContent is the equality read: x and y hold the same content, their children compared by
// the classes they already have.
func (a *aligner) sameContent(x, y *Node, xTerm, yTerm string) bool {
	a.reads++
	if x.Type != y.Type || x.Text != y.Text || xTerm != yTerm || len(x.Marks) != len(y.Marks) || len(x.Children) != len(y.Children) {
		return false
	}
	if !unchangedContentAttrs(x, y) {
		return false
	}
	for index := range x.Marks {
		if !sameMark(x.Marks[index], y.Marks[index]) {
			return false
		}
	}
	for index := range x.Children {
		if a.classes[x.Children[index]] != a.classes[y.Children[index]] {
			return false
		}
	}
	return true
}

// readKeys gives each block its key, places it among its parent's blocks, and pairs the two
// blocks of each key that occurs once in each tree.
func (a *aligner) readKeys(live, next *Node) {
	counts := map[blockKey][2]int{}
	first := map[blockKey]*Node{}
	var read func(parent *Node, side int)
	read = func(parent *Node, side int) {
		for index, block := range blockChildren(parent) {
			a.parent[block], a.index[block] = parent, index
			key := a.blockKey(block, side == 0)
			a.keys[block] = key
			count := counts[key]
			count[side]++
			counts[key] = count
			if side == 0 {
				first[key] = block
			}
			read(block, side)
		}
	}
	read(live, 0)
	read(next, 1)
	var pair func(parent *Node)
	pair = func(parent *Node) {
		for _, block := range blockChildren(parent) {
			if key := a.keys[block]; counts[key] == [2]int{1, 1} {
				held := first[key]
				a.unique[block], a.unique[held] = held, block
				a.pair(held, block, alignedPair{kind: pairUnique, standsIn: true, carries: true})
			}
			pair(block)
		}
	}
	pair(next)
}

// blockKey is a block's key (alignUpload). An uploaded block naming an id that is no id:X key
// keeps its content class, whose id term is the id it names, so it pairs only with a live block
// holding that id and the same content: its written id decides.
func (a *aligner) blockKey(block *Node, live bool) blockKey {
	if live {
		if id, holds := storedBlockID(block); holds && a.matchedID(id) {
			return blockKey{id: id}
		}
		return blockKey{class: a.classes[block]}
	}
	if id, names := a.named[block]; names && a.matchedID(id) {
		return blockKey{id: id}
	}
	return blockKey{class: a.classes[block]}
}

// matchedID reports whether exactly one uploaded block names id and exactly one live block, a
// typed block of the namer's type, holds it.
func (a *aligner) matchedID(id string) bool {
	holders, namer := a.holders[id], a.namerOf[id]
	return a.namers[id] == 1 && len(holders) == 1 && holders[0].Type == namer.Type && IsTypedBlock(namer.Type)
}

// pair records that next pairs with live as pair says, and queues the two for their children.
func (a *aligner) pair(live, next *Node, pair alignedPair) {
	pair.next = next
	a.pairs[live] = pair
	a.queue = append(a.queue, queuedPair{live: live, next: next, carries: pair.carries})
}

// alignChildren aligns the block children of a live parent with those of the uploaded parent it
// pairs with; carries says whether the pairs it finds carry ids. The anchors are the unique pairs
// among them that the longest common subsequence of all their keys keeps (anchors); every
// other unique pair is a move, paired already and in no gap. The children between two anchors,
// without the blocks of unique pairs, form a gap (alignGap).
func (a *aligner) alignChildren(liveParent, nextParent *Node, carries bool) {
	liveKids, nextKids := blockChildren(liveParent), blockChildren(nextParent)
	if len(liveKids) == 0 || len(nextKids) == 0 {
		return
	}
	liveFrom, nextFrom := 0, 0
	for _, anchor := range a.anchors(liveKids, nextKids, func(live, next *Node) bool { return a.unique[next] == live }) {
		a.alignGap(a.unpaired(liveKids[liveFrom:anchor.live]), a.unpaired(nextKids[nextFrom:anchor.next]), carries)
		liveFrom, nextFrom = anchor.live+1, anchor.next+1
	}
	a.alignGap(a.unpaired(liveKids[liveFrom:]), a.unpaired(nextKids[nextFrom:]), carries)
}

// unpaired is the blocks of run that no unique pair holds.
func (a *aligner) unpaired(run []*Node) []*Node {
	return slices.DeleteFunc(slices.Clone(run), func(block *Node) bool { return a.unique[block] != nil })
}

// anchors is the pairs of the longest common subsequence of the keys of two runs (subsequence)
// that anchor says stand for each other, in order. Past the budget it is the longest increasing
// subsequence of the pairs of keys that occur once in each run and that anchor accepts.
func (a *aligner) anchors(liveRun, nextRun []*Node, anchor func(live, next *Node) bool) []anchorPlace {
	liveKeys, nextKeys := a.keyNumbers(liveRun), a.keyNumbers(nextRun)
	places, walked := a.subsequence(nextKeys, liveKeys)
	if !walked {
		return increasingPlaces(onceInEach(liveKeys, nextKeys, func(place anchorPlace) bool {
			return anchor(liveRun[place.live], nextRun[place.next])
		}))
	}
	var anchors []anchorPlace
	for _, place := range places {
		if anchor(liveRun[place.live], nextRun[place.next]) {
			anchors = append(anchors, place)
		}
	}
	return anchors
}

// onceInEach is the pairs of places of each key that occurs once in live and once in next and that
// accept takes, in live's order.
func onceInEach(live, next []int, accept func(anchorPlace) bool) []anchorPlace {
	type seen struct{ count, at int }
	inNext := make(map[int]seen, len(next))
	for index, key := range next {
		inNext[key] = seen{count: inNext[key].count + 1, at: index}
	}
	inLive := make(map[int]int, len(live))
	for _, key := range live {
		inLive[key]++
	}
	var places []anchorPlace
	for index, key := range live {
		if found := inNext[key]; found.count == 1 && inLive[key] == 1 {
			if place := (anchorPlace{next: found.at, live: index}); accept(place) {
				places = append(places, place)
			}
		}
	}
	return places
}

// alignGap aligns one gap. The keys that occur once on each side of it and that the longest
// common subsequence of its keys keeps are gap anchors, found once: the gap's other such keys pair
// with nothing, and each sub-gap between two gap anchors, without them, is aligned by alignSubGap.
func (a *aligner) alignGap(liveGap, nextGap []*Node, carries bool) {
	if len(liveGap) == 0 || len(nextGap) == 0 {
		return
	}
	counts := make(map[blockKey][2]int, len(liveGap)+len(nextGap))
	for side, run := range [2][]*Node{liveGap, nextGap} {
		for _, block := range run {
			key := a.keys[block]
			count := counts[key]
			count[side]++
			counts[key] = count
		}
	}
	gapUnique := func(block *Node) bool { return counts[a.keys[block]] == [2]int{1, 1} }
	liveFrom, nextFrom := 0, 0
	for _, anchor := range a.anchors(liveGap, nextGap, func(live, _ *Node) bool { return gapUnique(live) }) {
		a.alignSubGap(
			slices.DeleteFunc(slices.Clone(liveGap[liveFrom:anchor.live]), gapUnique),
			slices.DeleteFunc(slices.Clone(nextGap[nextFrom:anchor.next]), gapUnique),
			carries,
		)
		a.pair(liveGap[anchor.live], nextGap[anchor.next], alignedPair{kind: pairGapUnique, standsIn: true, carries: carries})
		liveFrom, nextFrom = anchor.live+1, anchor.next+1
	}
	a.alignSubGap(
		slices.DeleteFunc(slices.Clone(liveGap[liveFrom:]), gapUnique),
		slices.DeleteFunc(slices.Clone(nextGap[nextFrom:]), gapUnique),
		carries,
	)
}

// alignSubGap pairs the common prefix and the common suffix of a sub-gap's keys, then the longest
// common subsequence of what lies between them (subsequence), and passes each run between two
// pairs to the run rule. A pair of one key stands in where the sub-gap holds as many blocks of
// that key on one side as on the other: where it holds more on one, the text cannot tell which of
// them is the live one. Past the budget the middle pairs nothing, and goes to the run rule without
// the blocks of the keys it holds on both sides, which no rule may pair at their place.
func (a *aligner) alignSubGap(liveRun, nextRun []*Node, carries bool) {
	if len(liveRun) == 0 || len(nextRun) == 0 {
		return
	}
	liveKeys, nextKeys := a.keyNumbers(liveRun), a.keyNumbers(nextRun)
	counts := make(map[int][2]int, len(liveKeys)+len(nextKeys))
	for side, keys := range [2][]int{liveKeys, nextKeys} {
		for _, key := range keys {
			count := counts[key]
			count[side]++
			counts[key] = count
		}
	}
	prefix := 0
	for prefix < len(liveKeys) && prefix < len(nextKeys) && liveKeys[prefix] == nextKeys[prefix] {
		prefix++
	}
	suffix := 0
	for prefix+suffix < len(liveKeys) && prefix+suffix < len(nextKeys) &&
		liveKeys[len(liveKeys)-suffix-1] == nextKeys[len(nextKeys)-suffix-1] {
		suffix++
	}
	pairs := make([]anchorPlace, 0, min(len(liveKeys), len(nextKeys)))
	for index := range prefix {
		pairs = append(pairs, anchorPlace{next: index, live: index})
	}
	liveMiddle, nextMiddle := liveKeys[prefix:len(liveKeys)-suffix], nextKeys[prefix:len(nextKeys)-suffix]
	middle, walked := a.subsequence(nextMiddle, liveMiddle)
	for _, place := range middle {
		pairs = append(pairs, anchorPlace{next: place.next + prefix, live: place.live + prefix})
	}
	for index := suffix; index > 0; index-- {
		pairs = append(pairs, anchorPlace{next: len(nextKeys) - index, live: len(liveKeys) - index})
	}
	run := func(live, next []*Node) ([]*Node, []*Node) { return live, next }
	if !walked {
		onBoth := map[int]bool{}
		for _, key := range liveMiddle {
			onBoth[key] = true
		}
		inNext := map[int]bool{}
		for _, key := range nextMiddle {
			inNext[key] = true
		}
		for key := range onBoth {
			onBoth[key] = inNext[key]
		}
		unshared := func(blocks []*Node) []*Node {
			return slices.DeleteFunc(slices.Clone(blocks), func(block *Node) bool { return onBoth[a.keyIDs[a.keys[block]]] })
		}
		run = func(live, next []*Node) ([]*Node, []*Node) { return unshared(live), unshared(next) }
	}
	liveFrom, nextFrom := 0, 0
	for _, place := range pairs {
		live, next := run(liveRun[liveFrom:place.live], nextRun[nextFrom:place.next])
		a.runRule(live, next, carries)
		count := counts[liveKeys[place.live]]
		a.pair(liveRun[place.live], nextRun[place.next], alignedPair{kind: pairRepeated, standsIn: count[0] == count[1], carries: carries})
		liveFrom, nextFrom = place.live+1, place.next+1
	}
	live, next := run(liveRun[liveFrom:], nextRun[nextFrom:])
	a.runRule(live, next, carries)
}

// keyNumbers is the number of each block's key, in order.
func (a *aligner) keyNumbers(blocks []*Node) []int {
	numbers := make([]int, len(blocks))
	for index, block := range blocks {
		key := a.keys[block]
		number, known := a.keyIDs[key]
		if !known {
			number = len(a.keyIDs)
			a.keyIDs[key] = number
		}
		numbers[index] = number
	}
	return numbers
}

// runRule pairs one run of live blocks with one run of uploaded blocks, by two rules. The first
// decides which blocks carry their ids, as updateChildren pairs a fragment's children: where the
// blocks at the left or the right end are untyped blocks of one kind it keeps them, by the larger
// child equality factor when both ends are, and a run of blocks neither end keeps is passed. The
// second decides which blocks stand in, each for a block changed in place where no other block
// could stand in the same place (standInPlace). No two blocks of one key meet here: the
// subsequence took every such pair, or past the budget alignSubGap left them out.
func (a *aligner) runRule(liveRun, nextRun []*Node, carries bool) {
	// An uploaded block whose markdown names an id is placed by that id alone, never in place of
	// another block.
	nextRun = slices.DeleteFunc(slices.Clone(nextRun), func(block *Node) bool {
		_, names := a.named[block]
		return names
	})
	left, right := 0, 0
	// A factor is kept for the end it was computed at, since the end that is not kept is weighed
	// again, unchanged, on the next pass.
	leftAt, rightAt := -1, -1
	var leftFactor, rightFactor int
	var kept []anchorPlace
	for len(liveRun)-left-right > 0 && len(nextRun)-left-right > 0 {
		leftLive, leftNext := liveRun[left], nextRun[left]
		rightLive, rightNext := liveRun[len(liveRun)-right-1], nextRun[len(nextRun)-right-1]
		leftMatches, rightMatches := leftLive.Type == leftNext.Type, rightLive.Type == rightNext.Type
		if leftMatches && rightMatches {
			if leftAt != left {
				leftFactor, leftAt = a.equalityFactor(leftNext, leftLive), left
			}
			if rightAt != right {
				rightFactor, rightAt = a.equalityFactor(rightNext, rightLive), right
			}
			if leftFactor < rightFactor {
				leftMatches = false
			} else {
				rightMatches = false
			}
		}
		switch {
		case leftMatches:
			if a.keep(leftLive, leftNext, carries) {
				kept = append(kept, anchorPlace{next: left, live: left})
			}
			left++
		case rightMatches:
			if a.keep(rightLive, rightNext, carries) {
				kept = append(kept, anchorPlace{next: len(nextRun) - right - 1, live: len(liveRun) - right - 1})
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
	a.standInPlace(liveRun, nextRun, kept)
}

// keep pairs two changed blocks of one kind the first rule keeps at their place, and reports
// whether it paired them. A typed block whose markdown does not name the live block's id is
// another block, however alike, so the rule keeps nothing of it; the second rule may still stand
// it in.
func (a *aligner) keep(live, next *Node, carries bool) bool {
	if IsTypedBlock(next.Type) {
		return false
	}
	a.pair(live, next, alignedPair{kind: pairChanged, carries: carries})
	return true
}

// standInPlace is the run's second rule: one live block against one uploaded block stands in,
// whatever their types, as that block changed in place; in a longer run a live block stands in
// for the uploaded block of its type only where its type occurs once on each side of the run,
// since a second block of that type could stand in the same place, and only where that pair
// crosses no other such pair and no pair the first rule kept (kept, by their places in the run):
// two blocks that changed places are not in place. A block the first rule did not keep stands in
// alone: it carries no id, nor do the pairs found among its children.
func (a *aligner) standInPlace(liveRun, nextRun []*Node, kept []anchorPlace) {
	if len(liveRun) == 0 || len(nextRun) == 0 {
		return
	}
	stand := func(live, next *Node) {
		if pair, kept := a.pairs[live]; kept && pair.next == next {
			pair.standsIn = true
			a.pairs[live] = pair
			return
		}
		a.pair(live, next, alignedPair{kind: pairChanged, standsIn: true})
	}
	if len(liveRun) == 1 && len(nextRun) == 1 {
		stand(liveRun[0], nextRun[0])
		return
	}
	liveCounts, nextCounts := map[string]int{}, map[string]int{}
	nextAt := map[string]int{}
	for _, block := range liveRun {
		liveCounts[block.Type]++
	}
	for index, block := range nextRun {
		nextCounts[block.Type]++
		nextAt[block.Type] = index
	}
	// The places of the pairs, in the live order. A run holds one pair a type at most, so the
	// crossing check costs the run's length times the count of block types.
	var places []anchorPlace
	for index, block := range liveRun {
		if liveCounts[block.Type] == 1 && nextCounts[block.Type] == 1 {
			places = append(places, anchorPlace{next: nextAt[block.Type], live: index})
		}
	}
	for _, place := range places {
		cross := func(other anchorPlace) bool {
			return other != place && (other.live < place.live) != (other.next < place.next)
		}
		crosses := slices.ContainsFunc(places, cross) || slices.ContainsFunc(kept, cross)
		if !crosses {
			stand(liveRun[place.live], nextRun[place.next])
		}
	}
}

// equalityFactor is computeChildEqualityFactor over two trees: how many of next's and live's
// children, normalized as updateChildren reads them, hold one content in their common prefix and
// suffix, read by their classes.
func (a *aligner) equalityFactor(next, live *Node) int {
	nextKids, liveKids := appendPNodeContent(nil, next.Children), appendPNodeContent(nil, live.Children)
	limit := min(len(nextKids), len(liveKids))
	left := 0
	for left < limit && a.sameChild(nextKids[left], liveKids[left]) {
		left++
	}
	right := 0
	for left+right < limit && a.sameChild(nextKids[len(nextKids)-right-1], liveKids[len(liveKids)-right-1]) {
		right++
	}
	return left + right
}

func (a *aligner) sameChild(next, live normalizedChild) bool {
	if next.isText() != live.isText() {
		return false
	}
	if !next.isText() {
		return a.classes[next.element] == a.classes[live.element]
	}
	return slices.EqualFunc(next.text, live.text, func(x, y *Node) bool { return a.classes[x] == a.classes[y] })
}

// subsequence is one longest common subsequence of the uploaded keys next and the live keys live,
// as pairs of indexes in order, with ties taken from the front, over the keys both runs hold: a
// key one run lacks can pair with nothing, so both runs are first read without such keys, which
// leaves a rewrite of a long run of blocks a short walk (frontWalk). The walk is charged against
// the budget; one that would pass it answers false and spends the budget, so each later step
// takes its path past the budget too.
func (a *aligner) subsequence(next, live []int) ([]anchorPlace, bool) {
	if len(next) == 0 || len(live) == 0 {
		return nil, true
	}
	inLive := map[int]bool{}
	for _, key := range live {
		inLive[key] = true
	}
	inNext := map[int]bool{}
	var nextKept, nextAt []int
	for index, key := range next {
		inNext[key] = true
		if inLive[key] {
			nextKept, nextAt = append(nextKept, key), append(nextAt, index)
		}
	}
	var liveKept, liveAt []int
	for index, key := range live {
		if inNext[key] {
			liveKept, liveAt = append(liveKept, key), append(liveAt, index)
		}
	}
	if len(nextKept) == 0 || len(liveKept) == 0 {
		return nil, true
	}
	pairs, charge, within := frontWalk(nextKept, liveKept, a.budget)
	if !within {
		a.budget, a.fellBack = 0, true
		return nil, false
	}
	a.budget -= charge
	a.charged += charge
	for index, place := range pairs {
		pairs[index] = anchorPlace{next: nextAt[place.next], live: liveAt[place.live]}
	}
	return pairs, true
}

// walkCharge is the charge of a walk over n and m keys at an edit distance d: at least the cells
// and the snake steps of Myers' greedy layers up to d, since layer e spans at most 2e+1 diagonals
// and the layers slide at most min(n, m) steps along each of the 2d+1 diagonals they span. A
// reference that knows only d charges the same.
func walkCharge(n, m, d int) int {
	return (d+1)*(d+1) + (2*d+1)*min(n, m)
}

// walkCheckpoint is how many layers frontWalk computes again from each layer it keeps: it holds
// one layer in walkCheckpoint and the walkCheckpoint layers of one stretch at a time, and computes
// each layer twice.
const walkCheckpoint = 64

// frontWalk is one longest common subsequence of next and live with ties taken from the front:
// the path a walk of the table of suffix lengths takes from the start, pairing two equal keys,
// else stepping past the uploaded key where that keeps the longest length, else past the live
// key. The walk reads the table through edit distances: past the uploaded key keeps the longest
// length where the rest from there is one edit shorter, and Myers' greedy layers of the reversed
// keys say which cells lie within e edits of the end (http://www.xmailserver.org/diff2.pdf,
// section 3: along one diagonal the distance does not fall, so the cells within e edits are those
// up to the furthest point the layer reaches). The walk needs the layers from the last to the
// first, so it keeps every walkCheckpoint-th layer and computes each stretch again from the one
// before it. It answers the pairs and the walk's charge (walkCharge), or false where the charge
// would pass limit: it stops before the first layer whose charge does, so its work stays within
// twice limit and a pass over the keys.
func frontWalk(next, live []int, limit int) ([]anchorPlace, int, bool) {
	n, m := len(next), len(live)
	if walkCharge(n, m, 0) > limit {
		return nil, 0, false
	}
	layers := reversedLayers{next: next, live: live}
	last := layers.start()
	kept := []greedyLayer{last}
	distance := 0
	var scratch [2][]int
	for last.at(n-m) != n {
		if walkCharge(n, m, distance+1) > limit {
			return nil, 0, false
		}
		distance++
		keep := distance%walkCheckpoint == 0
		last = layers.advance(last, distance-1, distance, &scratch, keep)
		if keep {
			kept = append(kept, last)
		}
	}
	pairs := make([]anchorPlace, 0, min(n, m))
	i, j := 0, 0
	snake := func() {
		for i < n && j < m && next[i] == live[j] {
			pairs = append(pairs, anchorPlace{next: i, live: j})
			i, j = i+1, j+1
		}
	}
	var stretch [walkCheckpoint][]int
	held := make([]greedyLayer, 0, walkCheckpoint)
	for checkpoint := (distance - 1) / walkCheckpoint; distance > 0 && checkpoint >= 0; checkpoint-- {
		from, to := checkpoint*walkCheckpoint, min((checkpoint+1)*walkCheckpoint, distance)
		held = append(held[:0], kept[checkpoint])
		for e := from + 1; e < to; e++ {
			layer := layers.step(held[len(held)-1], e, stretch[e-from])
			stretch[e-from] = layer.furthest
			held = append(held, layer)
		}
		for e := to - 1; e >= from; e-- {
			snake()
			switch {
			case i == n:
				j++
			case j == m:
				i++
			default:
				// Past the uploaded key, the walk stands at (i+1, j), which is (n-i-1, m-j) of the
				// reversed keys: it keeps the longest length where that cell lies within e edits.
				reached, diagonal := n-i-1, (n-i-1)-(m-j)
				if furthest := held[e-from].at(diagonal); furthest >= 0 && reached <= furthest {
					i++
				} else {
					j++
				}
			}
		}
	}
	snake()
	return pairs, walkCharge(n, m, distance), true
}

// increasingPlaces is the longest run of places, read in their order (the live order), whose
// uploaded indexes increase, with ties taken from the front: with S(x) the length of the longest
// such run that starts at place x, it starts at the first place of the largest S and takes each
// time the first later place whose uploaded index is larger and whose S is one less. It costs
// O(k log k) for k places, whose uploaded indexes differ.
func increasingPlaces(places []anchorPlace) []anchorPlace {
	if len(places) == 0 {
		return nil
	}
	starts := make([]int, len(places))
	// best[l] is the largest uploaded index that starts a run of length l+1 among the places read
	// so far, from the back; it falls as l grows, since a longer run's second place starts a
	// shorter one at a larger index.
	var best []int
	longest, first := 0, 0
	for x := len(places) - 1; x >= 0; x-- {
		at := places[x].next
		length, _ := slices.BinarySearchFunc(best, at, func(held, at int) int {
			if held > at {
				return -1
			}
			return 1
		})
		if length == len(best) {
			best = append(best, at)
		} else {
			best[length] = at
		}
		starts[x] = length + 1
		if starts[x] >= longest {
			longest, first = starts[x], x
		}
	}
	run := make([]anchorPlace, 0, longest)
	run = append(run, places[first])
	for x, want := first+1, longest-1; want > 0; x++ {
		if places[x].next > run[len(run)-1].next && starts[x] == want {
			run = append(run, places[x])
			want--
		}
	}
	return run
}

// reversedLayers computes Myers' greedy layers over the reversed keys: layer e holds, for each
// diagonal k = x-y within e of the main one, the furthest x reached with at most e edits from
// the end of both runs.
type reversedLayers struct{ next, live []int }

// greedyLayer is one layer: furthest[k-low] for each diagonal k from low, -1 where none is reached.
type greedyLayer struct {
	low      int
	furthest []int
}

func (l greedyLayer) at(diagonal int) int {
	if diagonal < l.low || diagonal >= l.low+len(l.furthest) {
		return -1
	}
	return l.furthest[diagonal-l.low]
}

func (r reversedLayers) same(x, y int) bool {
	return r.next[len(r.next)-1-x] == r.live[len(r.live)-1-y]
}

func (r reversedLayers) slide(x, y int) int {
	for x < len(r.next) && y < len(r.live) && r.same(x, y) {
		x, y = x+1, y+1
	}
	return x
}

func (r reversedLayers) start() greedyLayer {
	return greedyLayer{low: 0, furthest: []int{r.slide(0, 0)}}
}

// step is layer e from layer e-1, written into the storage of into. A diagonal of the other
// parity than e keeps the furthest point of e-1, and one of e's parity takes the furthest of the
// point it held, a step down from the diagonal above and a step right from the one below, then
// slides along equal keys.
func (r reversedLayers) step(previous greedyLayer, e int, into []int) greedyLayer {
	n, m := len(r.next), len(r.live)
	low, high := max(-e, -m), min(e, n)
	furthest := slices.Grow(into[:0], high-low+1)[:high-low+1]
	for diagonal := low; diagonal <= high; diagonal++ {
		best := previous.at(diagonal)
		if (e-diagonal)&1 == 0 {
			if down := previous.at(diagonal + 1); down >= 0 && down-diagonal <= m {
				best = max(best, down)
			}
			if right := previous.at(diagonal - 1); right >= 0 && right+1 <= n {
				best = max(best, right+1)
			}
			if best >= 0 {
				best = r.slide(best, best-diagonal)
			}
		}
		furthest[diagonal-low] = best
	}
	return greedyLayer{low: low, furthest: furthest}
}

// advance is layer to from layer from of e = at, stepped through the two buffers of scratch, which
// it grows and reuses; keep copies the answer out of them, for a caller that holds it while
// scratch is used again.
func (r reversedLayers) advance(from greedyLayer, at, to int, scratch *[2][]int, keep bool) greedyLayer {
	layer := from
	for e := at + 1; e <= to; e++ {
		buffer := &scratch[e&1]
		layer = r.step(layer, e, *buffer)
		*buffer = layer.furthest
	}
	if keep {
		layer.furthest = slices.Clone(layer.furthest)
	}
	return layer
}

// attrsHash is a hash of node's string, boolean, numeric and list attributes: its held core
// fields and the values of its typed block and carried attributes, the id and a typed block's
// server state left out. A core field that is not held adds nothing, since a core that is absent
// equals one whose fields are all unset, and a map value of nil adds nothing, since a name absent
// from one map equals that name holding nil in the other (sameAttrMap). The maps' entries are
// summed, so their order does not change the hash. buf is reused for the core fields and returned.
func attrsHash(node *Node, buf []attrEntry) (uint64, []attrEntry) {
	var hash uint64
	buf = node.Attrs.appendCoreEntries(buf[:0], node.Type, appendAttrs, false)
	for _, entry := range buf {
		hash += attrValueHash(entry.name, entry.value)
	}
	typ, typed := typedBlock(node.Type)
	for _, values := range []map[string]any{node.Attrs.Block, node.Attrs.carried} {
		for name, value := range values {
			if name == BlockIDAttr || typed && typ.Attributes.Get(name).Server {
				continue
			}
			hash += attrValueHash(name, value)
		}
	}
	return hash, buf
}

// attrValueHash is the hash of one attribute, zero for a value of nil or of a kind no comparison
// reads as equal to another's. A number hashes as the float64 every comparison reads it as
// (sameAttrNumber), with every NaN one value and a negative zero a zero, and a list as its items
// in order, so a list of strings and a list of values that holds the same strings hash alike.
func attrValueHash(name string, value any) uint64 {
	if value == nil {
		return 0
	}
	return hashUint64(hashString(fnvOffset, name), valueHash(value))
}

func valueHash(value any) uint64 {
	switch v := value.(type) {
	case string:
		return hashString(hashByte(fnvOffset, 0), v)
	case bool:
		if v {
			return hashByte(hashByte(fnvOffset, 1), 1)
		}
		return hashByte(hashByte(fnvOffset, 1), 0)
	case []string:
		hash := hashByte(fnvOffset, 3)
		for _, item := range v {
			hash = hashUint64(hash, valueHash(item))
		}
		return hash
	case []any:
		hash := hashByte(fnvOffset, 3)
		for _, item := range v {
			hash = hashUint64(hash, valueHash(item))
		}
		return hash
	case []float64:
		hash := hashByte(fnvOffset, 3)
		for _, item := range v {
			hash = hashUint64(hash, valueHash(item))
		}
		return hash
	}
	number, numeric := coreNumber(value)
	if !numeric {
		return hashByte(fnvOffset, 5)
	}
	switch {
	case math.IsNaN(number):
		number = math.NaN()
	case number == 0:
		number = 0
	}
	return hashUint64(hashByte(fnvOffset, 2), math.Float64bits(number))
}

// FNV-1a, 64 bits (https://datatracker.ietf.org/doc/html/draft-eastlake-fnv), written out so a
// hash of a whole document allocates nothing per node.
const (
	fnvOffset uint64 = 14695981039346656037
	fnvPrime  uint64 = 1099511628211
)

func hashByte(hash uint64, b byte) uint64 { return (hash ^ uint64(b)) * fnvPrime }

func hashString(hash uint64, text string) uint64 {
	for index := range len(text) {
		hash = hashByte(hash, text[index])
	}
	return hashByte(hash, 0xff)
}

func hashUint64(hash, value uint64) uint64 {
	for shift := 0; shift < 64; shift += 8 {
		hash = hashByte(hash, byte(value>>shift))
	}
	return hash
}
