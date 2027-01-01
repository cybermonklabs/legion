package docs

import (
	"encoding/binary"

	"github.com/reearth/ygo/crdt"
)

type stateContent struct {
	writers    int64
	pieces     int64
	types      int64
	keyed      int64
	valueBytes int64
	unread     int64
}

func (c *stateContent) add(other stateContent) {
	c.types += other.types
	c.keyed += other.keyed
	c.valueBytes += other.valueBytes
	c.unread += other.unread
}

func piecesOf(live *crdt.Doc) (pieces, writers int64) {
	waiting := live.PendingStats()
	return int64(live.StructCount() + waiting.Items + waiting.Guarded + waiting.DeleteRanges), int64(live.ClientCount())
}

func (c stateContent) charge(stored int64) int64 {
	values := min(c.valueBytes+c.unread, stored)
	return roomHeapFixed + c.writers*roomHeapPerWriter + c.pieces*roomHeapPerPiece + c.types*roomHeapPerType +
		c.keyed*roomHeapPerKey + (stored-values)*roomHeapPerTextByte + values*roomHeapPerStoredByte
}

const (
	wireGC      = 0
	wireDeleted = 1
	wireString  = 4
	wireEmbed   = 5
	wireFormat  = 6
	wireType    = 7
	wireAny     = 8
	wireSkip    = 10

	wireKindMask   = 0x1f
	wireHasOrigin  = 0x80
	wireHasRight   = 0x40
	wireHasKey     = 0x20
	wireParentRoot = 1

	wireElement = 3
	wireHook    = 5

	anyBytes     = 116
	anyArray     = 117
	anyObject    = 118
	anyString    = 119
	anyTrue      = 120
	anyFalse     = 121
	anyBigInt    = 122
	anyFloat64   = 123
	anyFloat32   = 124
	anyInteger   = 125
	anyNull      = 126
	anyUndefined = 127
)

const maxValueDepth = 100

func stateContentOf(update []byte) stateContent {
	content, _ := updateContentOf(update)
	return content
}

func updateContentOf(update []byte) (content stateContent, deletes []byte) {
	r := updateReader{rest: update}
	for writers := r.number(); writers > 0 && !r.unreadable; writers-- {
		pieces := r.number()
		r.numbers(2)
		for ; pieces > 0 && !r.unreadable; pieces-- {
			r.piece(&content)
		}
	}
	if r.unreadable {
		return stateContent{unread: int64(len(update))}, nil
	}
	return content, r.rest
}

func takenUpdate(update []byte) (content stateContent, charge int64) {
	content, deletes := updateContentOf(update)
	splits := 2 * deleteRanges(deletes) * roomHeapPerPiece
	return content, int64(len(update)-len(deletes))*roomHeapPerStoredByte + max(int64(len(deletes))*roomHeapPerStoredByte, splits)
}

func deleteRanges(deletes []byte) (ranges int64) {
	r := updateReader{rest: deletes}
	for writers := r.number(); writers > 0 && !r.unreadable; writers-- {
		r.number()
		for left := r.number(); left > 0 && !r.unreadable; left-- {
			r.numbers(2)
			ranges++
		}
	}
	return ranges
}

type updateReader struct {
	rest       []byte
	unreadable bool
}

func (r *updateReader) fail() {
	r.rest, r.unreadable = nil, true
}

func (r *updateReader) skip(n uint64) {
	if n > uint64(len(r.rest)) {
		r.fail()
		return
	}
	r.rest = r.rest[n:]
}

func (r *updateReader) octet() byte {
	if len(r.rest) == 0 {
		r.fail()
		return 0
	}
	octet := r.rest[0]
	r.rest = r.rest[1:]
	return octet
}

func (r *updateReader) number() uint64 {
	n, width := binary.Uvarint(r.rest)
	if width <= 0 {
		r.fail()
		return 0
	}
	r.rest = r.rest[width:]
	return n
}

func (r *updateReader) numbers(n int) {
	for range n {
		r.number()
	}
}

func (r *updateReader) text() {
	r.skip(r.number())
}

func (r *updateReader) piece(content *stateContent) {
	info := r.octet()
	kind := info & wireKindMask
	if kind == wireGC || kind == wireSkip {
		r.number()
		return
	}
	hasOrigin, hasRight, hasKey := info&wireHasOrigin != 0, info&wireHasRight != 0, info&wireHasKey != 0
	if hasOrigin {
		r.numbers(2)
	}
	if hasRight {
		r.numbers(2)
	}
	if hasKey {
		content.keyed++
	}
	if !hasOrigin && !hasRight {
		if r.octet() == wireParentRoot {
			r.text()
		} else {
			r.numbers(2)
		}
		if hasKey {
			r.text()
		}
	}
	before := len(r.rest)
	switch kind {
	case wireDeleted:
		r.number()
	case wireString:
		r.text()
	case wireType:
		content.types++
		if shape := r.octet(); shape == wireElement || shape == wireHook {
			r.text()
		}
	case wireEmbed:
		r.text()
		content.valueBytes += int64(before - len(r.rest))
	case wireFormat:
		r.text()
		r.text()
		content.valueBytes += int64(before - len(r.rest))
	case wireAny:
		r.values(r.number(), 0)
		content.valueBytes += int64(before - len(r.rest))
	default:
		r.fail()
	}
}

func (r *updateReader) values(n uint64, depth int) {
	for ; n > 0 && !r.unreadable; n-- {
		r.value(depth)
	}
}

func (r *updateReader) value(depth int) {
	if depth > maxValueDepth {
		r.fail()
		return
	}
	switch r.octet() {
	case anyUndefined, anyNull, anyTrue, anyFalse:
	case anyInteger:
		r.number()
	case anyFloat32:
		r.skip(4)
	case anyFloat64, anyBigInt:
		r.skip(8)
	case anyString, anyBytes:
		r.text()
	case anyArray:
		r.values(r.number(), depth+1)
	case anyObject:
		for entries := r.number(); entries > 0 && !r.unreadable; entries-- {
			r.text()
			r.value(depth + 1)
		}
	default:
		r.fail()
	}
}
