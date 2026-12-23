package pmdoc

import (
	"encoding/binary"
	"maps"
	"math"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
)

type alignedPair struct {
	next     *Node
	standsIn bool
	carry    *Node
}

type blockAlignment struct {
	pairs  map[*Node]alignedPair
	unread map[*Node]bool
}

const alignBudget = 1 << 26

func alignUpload(live, next *Node, written map[string]string, budget int) *blockAlignment {
	a := newAligner(live, next, written, budget)
	a.align(live, next)
	return &blockAlignment{pairs: a.pairs, unread: a.unread}
}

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
		unread:    map[*Node]bool{},
	}
	a.readNamed(next, "", written)
	a.readHolders(live)
	a.classify(live, true)
	a.classify(next, false)
	a.readKeys(live, true)
	a.readKeys(next, false)
	return a
}

type aligner struct {
	named     map[*Node]string
	namerOf   map[string]*Node
	namers    map[string]int
	holders   map[string][]*Node
	classes   map[*Node]int
	classOf   map[string]int
	written   map[*Node]int
	writtenOf map[string]int
	key       []byte
	entries   []attrEntry
	unknown   int
	keys      map[*Node]blockKey
	pairs     map[*Node]alignedPair
	unread    map[*Node]bool
	budget    int
	charged   int
	fellBack  bool
	spent     bool
}

func (a *aligner) spend(units int) bool {
	if a.spent || units < 0 || units > a.budget {
		a.budget, a.fellBack, a.spent = 0, true, true
		return false
	}
	a.budget -= units
	a.charged += units
	return true
}

func (a *aligner) writtenKey(block *Node) blockKey {
	if key := a.keys[block]; key.id != "" {
		return key
	}
	return blockKey{class: a.written[block]}
}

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

const (
	keyNil byte = iota + 1
	keyString
	keyTrue
	keyFalse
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

func (a *aligner) objectKey(key []byte, object map[string]any) []byte {
	key = binary.AppendUvarint(appendKeyNil(key, object == nil), uint64(len(object)))
	for _, name := range slices.Sorted(maps.Keys(object)) {
		key = a.rawKey(appendKeyString(key, name), object[name])
	}
	return key
}

func appendKeyString(key []byte, text string) []byte {
	return append(binary.AppendUvarint(key, uint64(len(text))), text...)
}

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

func (a *aligner) readKeys(root *Node, live bool) {
	for _, block := range blockChildren(root) {
		a.keys[block] = a.blockKey(block, live)
		a.readKeys(block, live)
	}
}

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

func (a *aligner) matchedID(id string) bool {
	holders, namer := a.holders[id], a.namerOf[id]
	return a.namers[id] == 1 && len(holders) == 1 && holders[0].Type == namer.Type && IsTypedBlock(namer.Type)
}
