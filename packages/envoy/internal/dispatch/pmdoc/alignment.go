package pmdoc

import (
	"encoding/binary"
	"maps"
	"math"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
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
	// their place, or of any kinds, which the run's second rule pairs alone, to stand in where their
	// parents are the two roots or a pair that stands in, and else only to align their children.
	pairChanged
)

// alignedPair is the uploaded block a live block pairs with, by which rule, whether it stands in
// for the live block in an upload's anchor rule (StandIns), and whether it carries the live
// block's id (carryBlockIDs).
type alignedPair struct {
	next     *Node
	kind     pairKind
	standsIn bool
	carries  bool
}

// blockAlignment is the one alignment of an upload with the live document that the id carry and
// the stand-ins read (alignUpload). pairs is keyed by the block of the compared live tree. classes
// is the content class of each node of both trees, one class for each content. charged is the
// work its walks were charged within the budget, and fellBack whether a step took its path past
// the budget.
type blockAlignment struct {
	pairs    map[*Node]alignedPair
	classes  map[*Node]int
	charged  int
	fellBack bool
}

// alignBudget is the work one upload's alignment may spend on its walks (walkCharge, summed), past
// which each later step pairs without a walk. Walks charged up to it take about 30 ms on one core,
// so an upload, which aligns once, spends at most about 30 ms more than a pass over its blocks,
// where a reupload of a large document takes 0.2 to 2 s; and no upload of a version over the one
// before it, over 2,620 such pairs of 35 documents at the mix of sizes production holds open, was
// charged more than 78,234, under 0.5% of it.
const alignBudget = 1 << 24

// alignUpload aligns next, an upload's tree as parsed, with live, the live document as the upload
// writes it (StripAnchorMarks), within budget, the work its walks may spend, which for an upload
// is alignBudget; written is the id the upload's markdown names for each block, by path
// (writtenBlockIDs). It runs in the upload's parse before any id is carried or minted, and reads
// ids only through written and through the live blocks' own: its pairs give the carry its ids
// (carryBlockIDs) and its stand-ins the upload's anchor rule (StandIns).
//
// The keys. Each node of both trees gets a content class from the leaves up: its type, text,
// attributes (a block's id and a typed block's server state left out, as unchangedContentAttrs
// leaves them out), marks with their attributes, its children's classes, and for a typed node an
// id term - on the upload's side the id its markdown names, on the live side its id where some
// uploaded block names that id - so two blocks share a class where they hold one content. The
// class is read from a map by an exact key of what the node itself holds and its children's
// classes (contentKey), so no class is found by comparing nodes. A block's key is its class, but
// for a typed block of the upload naming X where exactly one uploaded block names X and exactly
// one live block, a typed block of its type, holds X: both take the key id:X. An uploaded typed
// block naming an id that fails that test keeps its class, so it pairs only with a live block
// holding that id and the same content: its written id decides, and the run rules leave it out.
//
// The pairs. A key that occurs once in each tree pairs its two blocks wherever they stand. Then,
// from the two roots down and for each pair made, the children of the two parents align
// (alignChildren): the unique pairs that the longest common subsequence of all their keys keeps
// are anchors, and each gap between two anchors is aligned by the same step once more with
// uniqueness counted inside the gap (alignGap), then by its common ends and the longest common
// subsequence of its keys (alignSubGap), and last by the run rules, which keep a changed block of
// one kind at its place as updateChildren does and stand in a block changed in place where no
// other could stand there (runRule). Every pair's children align, so the unchanged blocks inside
// a changed one carry their ids, but a pair below the two roots stands in only where the pair of
// its parents stands in too: inside two blocks that do not stand for each other, another live
// block could stand in the same place. A pair of a key that occurs once in each whole tree, an
// id:X key's included, stands in wherever it stands, since no other block holds that key.
//
// The cost. The walks share one budget. Past it, a step pairs without a walk: the anchors of a
// child list and of a gap are the longest increasing subsequence of its unique pairs
// (increasingPlaces), and a sub-gap pairs its common ends and passes its middle to the run rule
// without the blocks of keys on both sides of it, which take fresh ids. Unique pairs need no walk.
func alignUpload(live, next *Node, written map[string]string, budget int) *blockAlignment {
	a := &aligner{
		budget:  budget,
		named:   map[*Node]string{},
		namerOf: map[string]*Node{},
		namers:  map[string]int{},
		holders: map[string][]*Node{},
		classes: map[*Node]int{},
		classOf: map[string]int{},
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
	a.queue = append(a.queue, queuedPair{live: live, next: next})
	for len(a.queue) > 0 {
		pair := a.queue[0]
		a.queue = a.queue[1:]
		a.standing = pair.live == live || a.pairs[pair.live].standsIn
		a.alignChildren(pair.live, pair.next)
	}
	return &blockAlignment{pairs: a.pairs, classes: a.classes, charged: a.charged, fellBack: a.fellBack}
}

// aligner is one run of alignUpload.
type aligner struct {
	// named is each uploaded block whose markdown names an id, namerOf the block naming each id
	// and namers how many name it; holders is the live blocks holding each id.
	named   map[*Node]string
	namerOf map[string]*Node
	namers  map[string]int
	holders map[string][]*Node
	// classes is each node's content class, classOf the class of each content key, key the key
	// being written and entries the attributes being read into it.
	classes map[*Node]int
	classOf map[string]int
	key     []byte
	entries []attrEntry
	// unknown numbers each attribute value of a kind no reader of a document makes (rawKey).
	unknown int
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
	// standing is whether the pair whose children align now is the two roots or stands in: a
	// pair made among those children stands in only then, but for a unique pair of the whole
	// trees (pairUnique).
	standing bool
}

// queuedPair is a pair whose children are still to align.
type queuedPair struct{ live, next *Node }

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

// classify gives node and each node under it a content class, from the leaves up: the class of
// its content key, one map read for each node.
func (a *aligner) classify(node *Node, live bool) int {
	for _, child := range node.Children {
		a.classify(child, live)
	}
	a.key = a.contentKey(a.key[:0], node, a.idTerm(node, live))
	class, known := a.classOf[string(a.key)]
	if !known {
		class = len(a.classOf) + 1
		a.classOf[string(a.key)] = class
	}
	a.classes[node] = class
	return class
}

// contentKey appends node's content key to key: its type, its text and its id term, its
// attributes as unchangedContentAttrs reads them, its marks as sameMark reads them, and its
// children's classes. It holds what the node holds itself and never its children's content, so
// the keys of a tree cost its size. Each value is written in the one form that every value the
// comparison holds equal to it takes (coreKey, carriedKey, rawKey), so two nodes have one key
// exactly where the comparison holds them equal.
func (a *aligner) contentKey(key []byte, node *Node, term string) []byte {
	key = appendKeyString(key, node.Type)
	key = appendKeyString(key, node.Text)
	key = appendKeyString(key, term)
	typ, typed := typedBlock(node.Type)
	ignored := func(name string) bool { return name == BlockIDAttr || typed && typ.Attributes.Get(name).Server }
	a.entries = node.Attrs.appendCoreEntries(a.entries[:0], node.Type, appendAttrs, false)
	key = a.entriesKey(key, a.entries, nil, true)
	a.entries = appendMapEntries(a.entries[:0], node.Attrs.Block)
	key = a.entriesKey(key, a.entries, ignored, false)
	a.entries = appendMapEntries(a.entries[:0], node.Attrs.carried)
	key = a.entriesKey(key, a.entries, ignored, false)
	key = binary.AppendUvarint(key, uint64(len(node.Marks)))
	for _, mark := range node.Marks {
		key = appendKeyString(key, mark.Type)
		// The core fields come first, then the carried values (MarkAttrs.appendEntries).
		a.entries = mark.Attrs.appendEntries(a.entries[:0], mark.Type, appendAttrs)
		core := 0
		for core < len(a.entries) && a.entries[core].core {
			core++
		}
		key = a.entriesKey(key, a.entries[:core], nil, true)
		key = a.entriesKey(key, a.entries[core:], nil, false)
	}
	key = binary.AppendUvarint(key, uint64(len(node.Children)))
	for _, child := range node.Children {
		key = binary.AppendUvarint(key, uint64(a.classes[child]))
	}
	return key
}

// entriesKey appends one set of attributes to key, as sameAttrMap compares two: each entry that
// is not ignored and whose value is not nil, since a name holding nil equals the name absent, in
// the order of their names, its name and its value - a core field's as coreKey writes it, any
// other as carriedKey does - then the end of the set. It sorts entries in place.
func (a *aligner) entriesKey(key []byte, entries []attrEntry, ignored func(string) bool, core bool) []byte {
	slices.SortFunc(entries, compareAttrEntries)
	for _, entry := range entries {
		if entry.value == nil || ignored != nil && ignored(entry.name) {
			continue
		}
		key = appendKeyString(append(key, 1), entry.name)
		if core {
			key = a.coreKey(key, entry.value)
		} else {
			key = a.carriedKey(key, entry.value)
		}
	}
	return append(key, 0)
}

// The kinds of value a key writes, so two values of two kinds never write one key.
const (
	keyNil byte = iota + 1
	keyString
	keyTrue
	keyFalse
	// keyNumber is a number of an attribute, of any numeric type (coreNumber), keyList a list of
	// one (sameCarriedValue); keyFloat64, keyFloat32 and the rest are values inside an object,
	// which equal only values of their own type (sameRawAttrValue).
	keyNumber
	keyList
	keyFloat64
	keyFloat32
	keyRawList
	keyFloats
	keyObject
	keyAttributes
	keyInt64
	keyBigInt
	keyBytes
	keyUnknown
)

// coreKey writes the value of a core field as the core's equal reads it: a number as
// sameAttrNumber reads it, and a list of widths by its numbers alone, an empty list as no list.
func (a *aligner) coreKey(key []byte, value any) []byte {
	if widths, list := value.([]float64); list {
		key = binary.AppendUvarint(append(key, keyList), uint64(len(widths)))
		for _, width := range widths {
			key = appendKeyNumber(append(key, keyNumber), width)
		}
		return key
	}
	return a.carriedKey(key, value)
}

// carriedKey writes an attribute's value as sameCarriedValue reads it: a number of any numeric
// type by its value, a list of values or of strings by its items, an empty list as no list, and
// any other value as sameRawAttrValue reads it. sameBlockValue reads a typed block's values alike.
func (a *aligner) carriedKey(key []byte, value any) []byte {
	if number, numeric := coreNumber(value); numeric {
		return appendKeyNumber(append(key, keyNumber), number)
	}
	switch items := value.(type) {
	case []any:
		key = binary.AppendUvarint(append(key, keyList), uint64(len(items)))
		for _, item := range items {
			key = a.carriedKey(key, item)
		}
		return key
	case []string:
		key = binary.AppendUvarint(append(key, keyList), uint64(len(items)))
		for _, item := range items {
			key = a.carriedKey(key, item)
		}
		return key
	}
	return a.rawKey(key, value)
}

// rawKey writes a value as sameRawAttrValue reads it, inside an object: a float64 or a float32
// equal only to one of its own type, as sameAttrNumber reads it; an int64, a bigint
// (encoding.BigInt) and a list of bytes - the integers and binaries a read from Yjs makes - equal
// only to one of its own type holding the same, a nil list of bytes apart from an empty one, as
// reflect.DeepEqual reads them; a list, a list of numbers and an object by their items, a nil one
// apart from an empty one; and a string or a boolean by its value. A value of any other kind,
// which no reader of a document makes, is written as no other value, so its node is a class of
// its own: two such values never share a class, where a key could otherwise hold two values
// reflect.DeepEqual tells apart.
func (a *aligner) rawKey(key []byte, value any) []byte {
	switch v := value.(type) {
	case nil:
		return append(key, keyNil)
	case string:
		return appendKeyString(append(key, keyString), v)
	case bool:
		if v {
			return append(key, keyTrue)
		}
		return append(key, keyFalse)
	case float64:
		return appendKeyNumber(append(key, keyFloat64), v)
	case float32:
		return appendKeyNumber(append(key, keyFloat32), float64(v))
	case int64:
		return binary.LittleEndian.AppendUint64(append(key, keyInt64), uint64(v))
	case encoding.BigInt:
		return binary.LittleEndian.AppendUint64(append(key, keyBigInt), uint64(v))
	case []byte:
		return append(binary.AppendUvarint(appendKeyNil(append(key, keyBytes), v == nil), uint64(len(v))), v...)
	case []any:
		key = binary.AppendUvarint(appendKeyNil(append(key, keyRawList), v == nil), uint64(len(v)))
		for _, item := range v {
			key = a.rawKey(key, item)
		}
		return key
	case []float64:
		key = binary.AppendUvarint(appendKeyNil(append(key, keyFloats), v == nil), uint64(len(v)))
		for _, number := range v {
			key = appendKeyNumber(key, number)
		}
		return key
	case map[string]any:
		return a.objectKey(append(key, keyObject), v)
	case crdt.Attributes:
		return a.objectKey(append(key, keyAttributes), v)
	}
	a.unknown++
	return binary.AppendUvarint(append(key, keyUnknown), uint64(a.unknown))
}

// objectKey writes an object as sameRawAttrMap reads it: a nil one apart from an empty one, and
// each of its names, a name holding nil among them, with its value, in the order of the names.
func (a *aligner) objectKey(key []byte, object map[string]any) []byte {
	key = binary.AppendUvarint(appendKeyNil(key, object == nil), uint64(len(object)))
	for _, name := range slices.Sorted(maps.Keys(object)) {
		key = a.rawKey(appendKeyString(key, name), object[name])
	}
	return key
}

// appendKeyString appends text after its length, so no two texts in a row write one key.
func appendKeyString(key []byte, text string) []byte {
	return append(binary.AppendUvarint(key, uint64(len(text))), text...)
}

// appendKeyNumber appends number as sameAttrNumber reads it: every NaN one value, and a negative
// zero a zero.
func appendKeyNumber(key []byte, number float64) []byte {
	switch {
	case math.IsNaN(number):
		number = math.NaN()
	case number == 0:
		number = 0
	}
	return binary.LittleEndian.AppendUint64(key, math.Float64bits(number))
}

func appendKeyNil(key []byte, isNil bool) []byte {
	if isNil {
		return append(key, 1)
	}
	return append(key, 0)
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

// pair records that next pairs with live as pair says and queues the two for their children. The
// pair stands in only where it is unique in both whole trees or its parents are the two roots or a
// pair that stands in (standing): inside two blocks that do not stand for each other, another live
// block could stand in the same place.
func (a *aligner) pair(live, next *Node, pair alignedPair) {
	pair.next = next
	pair.standsIn = pair.standsIn && (pair.kind == pairUnique || a.standing)
	a.pairs[live] = pair
	a.queue = append(a.queue, queuedPair{live: live, next: next})
}

// alignChildren aligns the block children of a live parent with those of the uploaded parent it
// pairs with. The anchors are the unique pairs among them that the longest common subsequence of
// all their keys keeps (anchors); every other unique pair is a move, paired already and in no
// gap. The children between two anchors, without the blocks of unique pairs, form a gap
// (alignGap).
func (a *aligner) alignChildren(liveParent, nextParent *Node) {
	liveKids, nextKids := blockChildren(liveParent), blockChildren(nextParent)
	if len(liveKids) == 0 || len(nextKids) == 0 {
		return
	}
	liveFrom, nextFrom := 0, 0
	for _, anchor := range a.anchors(liveKids, nextKids, func(live, next *Node) bool { return a.unique[next] == live }) {
		a.alignGap(a.unpaired(liveKids[liveFrom:anchor.live]), a.unpaired(nextKids[nextFrom:anchor.next]))
		liveFrom, nextFrom = anchor.live+1, anchor.next+1
	}
	a.alignGap(a.unpaired(liveKids[liveFrom:]), a.unpaired(nextKids[nextFrom:]))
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
func (a *aligner) alignGap(liveGap, nextGap []*Node) {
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
		)
		a.pair(liveGap[anchor.live], nextGap[anchor.next], alignedPair{kind: pairGapUnique, standsIn: true, carries: true})
		liveFrom, nextFrom = anchor.live+1, anchor.next+1
	}
	a.alignSubGap(
		slices.DeleteFunc(slices.Clone(liveGap[liveFrom:]), gapUnique),
		slices.DeleteFunc(slices.Clone(nextGap[nextFrom:]), gapUnique),
	)
}

// alignSubGap pairs the common prefix and the common suffix of a sub-gap's keys, then the longest
// common subsequence of what lies between them (subsequence), and passes each run between two
// pairs to the run rule. A pair of one key stands in where the sub-gap holds as many blocks of
// that key on one side as on the other: where it holds more on one, the text cannot tell which of
// them is the live one. Past the budget the middle pairs nothing, and goes to the run rule without
// the blocks of the keys it holds on both sides, which no rule may pair at their place.
func (a *aligner) alignSubGap(liveRun, nextRun []*Node) {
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
		a.runRule(live, next)
		count := counts[liveKeys[place.live]]
		a.pair(liveRun[place.live], nextRun[place.next], alignedPair{kind: pairRepeated, standsIn: count[0] == count[1], carries: true})
		liveFrom, nextFrom = place.live+1, place.next+1
	}
	live, next := run(liveRun[liveFrom:], nextRun[nextFrom:])
	a.runRule(live, next)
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
func (a *aligner) runRule(liveRun, nextRun []*Node) {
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
			if a.keep(leftLive, leftNext) {
				kept = append(kept, anchorPlace{next: left, live: left})
			}
			left++
		case rightMatches:
			if a.keep(rightLive, rightNext) {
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
func (a *aligner) keep(live, next *Node) bool {
	if IsTypedBlock(next.Type) {
		return false
	}
	a.pair(live, next, alignedPair{kind: pairChanged, carries: true})
	return true
}

// standInPlace is the run's second rule: one live block against one uploaded block stands in,
// whatever their types, as that block changed in place; in a longer run a live block stands in
// for the uploaded block of its type only where its type occurs once on each side of the run,
// since a second block of that type could stand in the same place, and only where that pair
// crosses no other such pair and no pair the first rule kept (kept, by their places in the run):
// two blocks that changed places are not in place. A block the first rule did not keep stands in
// alone and carries no id of its own, while the unchanged blocks the alignment pairs among its
// children carry theirs, as they would under any other parent. Under parents that do not stand in
// (aligner.standing) no block stands in, and a block the first rule did not keep still pairs, so
// the unchanged blocks among its children carry their ids.
func (a *aligner) standInPlace(liveRun, nextRun []*Node, kept []anchorPlace) {
	if len(liveRun) == 0 || len(nextRun) == 0 {
		return
	}
	stand := func(live, next *Node) {
		if pair, kept := a.pairs[live]; kept && pair.next == next {
			pair.standsIn = a.standing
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
