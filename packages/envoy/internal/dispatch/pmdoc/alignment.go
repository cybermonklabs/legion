package pmdoc

import (
	"encoding/binary"
	"maps"
	"math"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
)

// alignedPair is the uploaded block a live block pairs with, whether it stands in for the live
// block in an upload's anchor rule (StandIns), and carry, the uploaded block that takes the live
// block's id (carryBlockIDs), nil for none: next, or the one block of a whole content that occurs
// once in each tree (align).
type alignedPair struct {
	next     *Node
	standsIn bool
	carry    *Node
}

// blockAlignment is the one alignment of an upload with the live document that the id carry and
// the stand-ins read (alignUpload), keyed by the block of the compared live tree.
type blockAlignment struct {
	pairs map[*Node]alignedPair
}

// alignBudget is the work one upload's readings may spend: the steps and the leaves of their
// searches, the cells of their alignments in order and the links of their chains, each charged
// by its time over a search step's, summed. Past it a part of the free blocks falls back.
const alignBudget = 1 << 26

// alignUpload aligns next, an upload's tree as parsed, with live, the live document as the upload
// writes it (StripAnchorMarks), within budget, the work its readings may spend, which for an
// upload is alignBudget; written is the id the upload's markdown names for each block, by path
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
// holding that id and the same content: its written id decides.
//
// The pairs and the stand-ins come from the readings of the two trees, by their keys as an upload
// can write them (align).
func alignUpload(live, next *Node, written map[string]string, budget int) *blockAlignment {
	a := newAligner(live, next, written, budget)
	a.align(live, next)
	return &blockAlignment{pairs: a.pairs}
}

// newAligner is the aligner of next with live within budget that has read both trees' names,
// classes and keys, as alignUpload reads them.
func newAligner(live, next *Node, written map[string]string, budget int) *aligner {
	a := &aligner{
		budget:    budget,
		named:     map[*Node]string{},
		namerOf:   map[string]*Node{},
		namers:    map[string]int{},
		holders:   map[string][]*Node{},
		classes:   map[*Node]int{},
		classOf:   map[string]int{},
		written:   map[*Node]int{},
		writtenOf: map[string]int{},
		keys:      map[*Node]blockKey{},
		pairs:     map[*Node]alignedPair{},
	}
	a.readNamed(next, "", written)
	a.readHolders(live)
	a.classify(live, true)
	a.classify(next, false)
	a.readKeys(live, true)
	a.readKeys(next, false)
	return a
}

// aligner is one run of alignUpload.
type aligner struct {
	// named is each uploaded block whose markdown names an id, namerOf the block naming each id
	// and namers how many name it; holders is the live blocks holding each id.
	named   map[*Node]string
	namerOf map[string]*Node
	namers  map[string]int
	holders map[string][]*Node
	// classes is each node's content class, classOf the class of each content key, written and
	// writtenOf the same for the content as an upload can write it, key the key being written and
	// entries the attributes being read into it.
	classes   map[*Node]int
	classOf   map[string]int
	written   map[*Node]int
	writtenOf map[string]int
	key       []byte
	entries   []attrEntry
	// unknown numbers each attribute value of a kind no reader of a document makes (rawKey).
	unknown int
	// keys is each block's key, and pairs the alignment's pairs.
	keys  map[*Node]blockKey
	pairs map[*Node]alignedPair
	// budget is the work left for the readings, and charged what they were charged and fellBack
	// whether a part of them passed its share.
	budget   int
	charged  int
	fellBack bool
	// exhaustive makes the search read every reading its pools and bounds leave out, which only
	// the check that they change none of its answers asks for.
	exhaustive bool
}

// spend charges units of work to the budget; one that would pass it spends the budget and
// answers false.
func (a *aligner) spend(units int) bool {
	if units > a.budget {
		a.budget, a.fellBack = 0, true
		return false
	}
	a.budget -= units
	a.charged += units
	return true
}

// writtenKey is a block's key as an upload can write it: an id:X key as it is, and else the
// block's written class.
func (a *aligner) writtenKey(block *Node) blockKey {
	if key := a.keys[block]; key.id != "" {
		return key
	}
	return blockKey{class: a.written[block]}
}

// blockKey is a block's key: its content class, or for an id:X block, X.
type blockKey struct {
	class int
	id    string
}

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

// classify gives node and each node under it a content class and a written class, from the
// leaves up: the class of its content key, and of that key without the attribute values outside
// the schema, which no markdown writes, one map read for each.
func (a *aligner) classify(node *Node, live bool) {
	for _, child := range node.Children {
		a.classify(child, live)
	}
	term := a.idTerm(node, live)
	for _, view := range [2]struct {
		classes map[*Node]int
		classOf map[string]int
		carried bool
	}{{a.classes, a.classOf, true}, {a.written, a.writtenOf, false}} {
		a.key = a.contentKey(a.key[:0], node, term, view.classes, view.carried)
		class, known := view.classOf[string(a.key)]
		if !known {
			class = len(view.classOf) + 1
			view.classOf[string(a.key)] = class
		}
		view.classes[node] = class
	}
}

// contentKey appends node's content key to key: its type, its text and its id term, its
// attributes as unchangedContentAttrs reads them, its marks as sameMark reads them, and its
// children's classes, read from classes. It holds what the node holds itself and never its
// children's content, so the keys of a tree cost its size. Each value is written in the one form
// that every value the comparison holds equal to it takes (coreKey, carriedKey, rawKey), so two
// nodes have one key exactly where the comparison holds them equal. Without carried it leaves out
// the values outside the schema of the node and of its marks.
func (a *aligner) contentKey(key []byte, node *Node, term string, classes map[*Node]int, carried bool) []byte {
	key = appendKeyString(key, node.Type)
	key = appendKeyString(key, node.Text)
	key = appendKeyString(key, term)
	typ, typed := typedBlock(node.Type)
	ignored := func(name string) bool { return name == BlockIDAttr || typed && typ.Attributes.Get(name).Server }
	a.entries = node.Attrs.appendCoreEntries(a.entries[:0], node.Type, appendAttrs, false)
	key = a.entriesKey(key, a.entries, nil, true)
	a.entries = appendMapEntries(a.entries[:0], node.Attrs.Block)
	key = a.entriesKey(key, a.entries, ignored, false)
	if carried {
		a.entries = appendMapEntries(a.entries[:0], node.Attrs.carried)
		key = a.entriesKey(key, a.entries, ignored, false)
	}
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
		if carried {
			key = a.entriesKey(key, a.entries[core:], nil, false)
		}
	}
	key = binary.AppendUvarint(key, uint64(len(node.Children)))
	for _, child := range node.Children {
		key = binary.AppendUvarint(key, uint64(classes[child]))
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

// readKeys gives each block under root its key.
func (a *aligner) readKeys(root *Node, live bool) {
	for _, block := range blockChildren(root) {
		a.keys[block] = a.blockKey(block, live)
		a.readKeys(block, live)
	}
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
