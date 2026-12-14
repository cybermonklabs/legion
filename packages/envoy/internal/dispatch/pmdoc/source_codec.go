package pmdoc

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
)

// SourceCodecRevision is the revision EncodeSource writes into its header.
const SourceCodecRevision = 1

// ErrSourceCodec is wrapped by every encode and decode failure.
var ErrSourceCodec = errors.New("pmdoc: source codec")

// sourceMagic opens every source; the codec revision follows it.
const sourceMagic = "proof-source\x00"

// The tag of each kind of value a source holds. Stored sources name their values by these
// numbers, so a number is never reused for another kind.
const (
	sourceNil         byte = 0
	sourceBool        byte = 1
	sourceString      byte = 2
	sourceInt         byte = 3
	sourceInt64       byte = 4
	sourceBigInt      byte = 5
	sourceFloat32     byte = 6
	sourceFloat64     byte = 7
	sourceBytes       byte = 8
	sourceList        byte = 9
	sourceStrings     byte = 10
	sourceFloats      byte = 11
	sourceMap         byte = 12
	sourceAttributes  byte = 13
	sourceBlockValues byte = 14
)

// The fewest bytes a node, a mark, a core field and a map entry take: a count claiming more of
// them than the bytes left could hold is refused before anything is allocated for it.
const (
	minSourceNode  = 8
	minSourceMark  = 3
	minSourceField = 2
	minSourceEntry = 2
)

// EncodeSource writes n, the tree a producer holds, as a source: a deterministic binary encoding
// DecodeSource reads back as the same tree, value for value. It keeps what Node.JSON and
// TokenJSON do not: nil apart from empty, each attribute's absent, null or held state, a nil Core
// apart from a core struct holding nothing, typed fields apart from carried values of the same
// name, each value's concrete kind and each float's IEEE bits. A value of a kind with no tag, a nil
// node, or a core struct the codec of its node's or mark's type does not read is an
// ErrSourceCodec, never dropped or converted.
//
// A source is sourceMagic, the codec revision, then the root node. A node is its type, its text,
// its block id, its core fields, its typed block values, its carried values, its marks and its
// children; a mark is its type, its core fields and its carried values. An attribute is its state
// (attrState) as a byte, then its value when held. Core fields are a presence byte, then the field
// count and each field of the codec of the node's or mark's type, in the codec's order, as its
// name and its attribute. A list, a map and a node's marks and children are a presence byte (0 for
// nil), then the count and the items, a map's entries in increasing order of their keys' bytes. A
// value is its tag, then a string, a signed varint for an integer, the little-endian IEEE bits of
// a float, a byte 0 or 1 for a bool, or a list or a map. A string is its length and its bytes, and
// every length, count and the revision are unsigned varints.
func EncodeSource(n *Node) ([]byte, error) {
	if n == nil {
		return nil, fmt.Errorf("%w: no tree to encode", ErrSourceCodec)
	}
	w := sourceWriter{buf: binary.AppendUvarint([]byte(sourceMagic), SourceCodecRevision)}
	w.node(n)
	if w.err != nil {
		return nil, w.err
	}
	return w.buf, nil
}

// DecodeSource reads a source EncodeSource wrote back into the tree it encoded, newly allocated
// and sharing no bytes with data. It reads only what EncodeSource writes - its revision, the
// shortest varints, map keys in increasing order, every byte of data - and answers anything else
// with ErrSourceCodec, never a partial or defaulted tree.
func DecodeSource(data []byte) (*Node, error) {
	rest, ok := bytes.CutPrefix(data, []byte(sourceMagic))
	if !ok {
		return nil, fmt.Errorf("%w: no source header", ErrSourceCodec)
	}
	r := sourceReader{data: rest}
	if revision := r.uvarint(); r.err == nil && revision != SourceCodecRevision {
		return nil, fmt.Errorf("%w: codec revision %d; this build reads revision %d", ErrSourceCodec, revision, SourceCodecRevision)
	}
	n := r.node()
	if len(r.data) != 0 {
		r.fail("%d bytes after the tree", len(r.data))
	}
	if r.err != nil {
		return nil, r.err
	}
	return n, nil
}

type sourceWriter struct {
	buf []byte
	err error
}

func (w *sourceWriter) fail(format string, args ...any) {
	if w.err == nil {
		w.err = fmt.Errorf("%w: %s", ErrSourceCodec, fmt.Sprintf(format, args...))
	}
}

func (w *sourceWriter) uvarint(v uint64) { w.buf = binary.AppendUvarint(w.buf, v) }

func (w *sourceWriter) string(s string) {
	w.uvarint(uint64(len(s)))
	w.buf = append(w.buf, s...)
}

// presence writes whether a list or a map is non-nil, and returns whether its items follow.
func (w *sourceWriter) presence(held bool) bool {
	if held {
		w.buf = append(w.buf, 1)
	} else {
		w.buf = append(w.buf, 0)
	}
	return held
}

func (w *sourceWriter) node(n *Node) {
	if w.err != nil {
		return
	}
	if n == nil {
		w.fail("a nil node")
		return
	}
	w.string(n.Type)
	w.string(n.Text)
	writeSourceAttr(w, n.Attrs.BlockID)
	writeSourceCore(w, n.Type, n.Attrs.Core, nodeAttrCodecs)
	w.entries(n.Attrs.Block)
	w.entries(n.Attrs.carried)
	if w.presence(n.Marks != nil) {
		w.uvarint(uint64(len(n.Marks)))
		for _, m := range n.Marks {
			w.string(m.Type)
			writeSourceCore(w, m.Type, m.Attrs.Core, markAttrCodecs)
			w.entries(m.Attrs.carried)
		}
	}
	if w.presence(n.Children != nil) {
		w.uvarint(uint64(len(n.Children)))
		for _, child := range n.Children {
			w.node(child)
		}
	}
}

func (w *sourceWriter) entries(m map[string]any) {
	if !w.presence(m != nil) {
		return
	}
	w.uvarint(uint64(len(m)))
	for _, key := range slices.Sorted(maps.Keys(m)) {
		w.string(key)
		w.value(m[key])
	}
}

func (w *sourceWriter) value(value any) {
	switch v := value.(type) {
	case nil:
		w.buf = append(w.buf, sourceNil)
	case bool:
		b := byte(0)
		if v {
			b = 1
		}
		w.buf = append(w.buf, sourceBool, b)
	case string:
		w.buf = append(w.buf, sourceString)
		w.string(v)
	case int:
		w.buf = binary.AppendVarint(append(w.buf, sourceInt), int64(v))
	case int64:
		w.buf = binary.AppendVarint(append(w.buf, sourceInt64), v)
	case encoding.BigInt:
		w.buf = binary.AppendVarint(append(w.buf, sourceBigInt), int64(v))
	case float32:
		w.buf = binary.LittleEndian.AppendUint32(append(w.buf, sourceFloat32), math.Float32bits(v))
	case float64:
		w.buf = binary.LittleEndian.AppendUint64(append(w.buf, sourceFloat64), math.Float64bits(v))
	case []byte:
		w.buf = append(w.buf, sourceBytes)
		if w.presence(v != nil) {
			w.uvarint(uint64(len(v)))
			w.buf = append(w.buf, v...)
		}
	case []any:
		w.buf = append(w.buf, sourceList)
		if w.presence(v != nil) {
			w.uvarint(uint64(len(v)))
			for _, item := range v {
				w.value(item)
			}
		}
	case []string:
		w.buf = append(w.buf, sourceStrings)
		if w.presence(v != nil) {
			w.uvarint(uint64(len(v)))
			for _, item := range v {
				w.string(item)
			}
		}
	case []float64:
		w.buf = append(w.buf, sourceFloats)
		if w.presence(v != nil) {
			w.uvarint(uint64(len(v)))
			for _, item := range v {
				w.buf = binary.LittleEndian.AppendUint64(w.buf, math.Float64bits(item))
			}
		}
	case map[string]any:
		w.buf = append(w.buf, sourceMap)
		w.entries(v)
	case crdt.Attributes:
		w.buf = append(w.buf, sourceAttributes)
		w.entries(v)
	case BlockValues:
		w.buf = append(w.buf, sourceBlockValues)
		w.entries(v)
	default:
		w.fail("no source tag for a value of type %T", value)
	}
}

func writeSourceAttr[T any](w *sourceWriter, attr Attr[T]) {
	w.buf = append(w.buf, byte(attr.state))
	if attr.state == attrHeld {
		w.value(attr.value)
	}
}

func writeSourceField[T any](w *sourceWriter, name string, attr Attr[T]) {
	w.string(name)
	writeSourceAttr(w, attr)
}

// writeSourceCore writes core through the codec of typ, the node's or mark's type, which alone
// tells the decoder the core struct's kind.
func writeSourceCore[I any](w *sourceWriter, typ string, core I, codecs map[string]attrCodec[I]) {
	if !w.presence(any(core) != nil) {
		return
	}
	c, ok := codecs[typ]
	if !ok || !c.accepts(core) {
		w.fail("%q cannot hold core fields %T", typ, core)
		return
	}
	w.uvarint(uint64(len(c.decls)))
	c.visit(core, attrVisit{action: encodeSourceAttrs, sourceOut: w})
}

// sourceReader reads a source until its first fault, which it keeps, and reads nothing after it.
type sourceReader struct {
	data []byte
	err  error
}

func (r *sourceReader) fail(format string, args ...any) {
	if r.err == nil {
		r.err = fmt.Errorf("%w: %s", ErrSourceCodec, fmt.Sprintf(format, args...))
	}
	r.data = nil
}

func (r *sourceReader) byte() byte {
	if len(r.data) == 0 {
		r.fail("truncated")
		return 0
	}
	b := r.data[0]
	r.data = r.data[1:]
	return b
}

// take is the next n bytes, nil when fewer are left. They are data's own, for the caller to copy.
func (r *sourceReader) take(n int) []byte {
	if n > len(r.data) {
		r.fail("truncated")
		return nil
	}
	b := r.data[:n]
	r.data = r.data[n:]
	return b
}

func (r *sourceReader) uvarint() uint64 {
	v, n := binary.Uvarint(r.data)
	if !r.skipVarint(n) {
		return 0
	}
	return v
}

func (r *sourceReader) varint() int64 {
	v, n := binary.Varint(r.data)
	if !r.skipVarint(n) {
		return 0
	}
	return v
}

// skipVarint consumes the varint of n bytes binary.Uvarint or binary.Varint read, refusing one
// that ended early, overflowed or was longer than its shortest form, which EncodeSource never
// writes.
func (r *sourceReader) skipVarint(n int) bool {
	switch {
	case n == 0:
		r.fail("truncated")
	case n < 0:
		r.fail("a varint overflows 64 bits")
	case n > 1 && r.data[n-1] == 0:
		r.fail("a varint is longer than its shortest form")
	default:
		r.data = r.data[n:]
		return true
	}
	return false
}

// count reads a count of items of at least size bytes each.
func (r *sourceReader) count(size int) int {
	n := r.uvarint()
	if n > uint64(len(r.data)/size) {
		r.fail("a count of %d where %d bytes are left", n, len(r.data))
		return 0
	}
	return int(n)
}

func (r *sourceReader) string() string { return string(r.take(r.count(1))) }

func (r *sourceReader) presence() bool {
	switch b := r.byte(); b {
	case 0:
		return false
	case 1:
		return true
	default:
		r.fail("a presence byte of %d", b)
		return false
	}
}

func (r *sourceReader) node() *Node {
	n := &Node{}
	n.Type = r.string()
	n.Text = r.string()
	readSourceAttr(r, &n.Attrs.BlockID)
	n.Attrs.Core = readSourceCore(r, n.Type, nodeAttrCodecs)
	n.Attrs.Block = r.entries()
	n.Attrs.carried = r.entries()
	if r.presence() {
		n.Marks = make([]Mark, r.count(minSourceMark))
		for i := range n.Marks {
			m := &n.Marks[i]
			m.Type = r.string()
			m.Attrs.Core = readSourceCore(r, m.Type, markAttrCodecs)
			m.Attrs.carried = r.entries()
		}
	}
	if r.presence() {
		n.Children = make([]*Node, r.count(minSourceNode))
		for i := range n.Children {
			n.Children[i] = r.node()
		}
	}
	return n
}

func (r *sourceReader) entries() map[string]any {
	if !r.presence() {
		return nil
	}
	n := r.count(minSourceEntry)
	m := make(map[string]any, n)
	var previous string
	for i := range n {
		key := r.string()
		if i > 0 && key <= previous {
			r.fail("map key %q after %q", key, previous)
			return nil
		}
		m[key] = r.value()
		previous = key
	}
	return m
}

func (r *sourceReader) value() any {
	switch tag := r.byte(); tag {
	case sourceNil:
		return nil
	case sourceBool:
		switch b := r.byte(); b {
		case 0:
			return false
		case 1:
			return true
		default:
			r.fail("a bool byte of %d", b)
		}
	case sourceString:
		return r.string()
	case sourceInt:
		v := r.varint()
		if int64(int(v)) != v {
			r.fail("int %d does not fit this platform's int", v)
			return nil
		}
		return int(v)
	case sourceInt64:
		return r.varint()
	case sourceBigInt:
		return encoding.BigInt(r.varint())
	case sourceFloat32:
		if b := r.take(4); b != nil {
			return math.Float32frombits(binary.LittleEndian.Uint32(b))
		}
	case sourceFloat64:
		if b := r.take(8); b != nil {
			return math.Float64frombits(binary.LittleEndian.Uint64(b))
		}
	case sourceBytes:
		if !r.presence() {
			return []byte(nil)
		}
		out := make([]byte, r.count(1))
		copy(out, r.take(len(out)))
		return out
	case sourceList:
		if !r.presence() {
			return []any(nil)
		}
		out := make([]any, r.count(1))
		for i := range out {
			out[i] = r.value()
		}
		return out
	case sourceStrings:
		if !r.presence() {
			return []string(nil)
		}
		out := make([]string, r.count(1))
		for i := range out {
			out[i] = r.string()
		}
		return out
	case sourceFloats:
		if !r.presence() {
			return []float64(nil)
		}
		out := make([]float64, r.count(8))
		for i := range out {
			out[i] = math.Float64frombits(binary.LittleEndian.Uint64(r.take(8)))
		}
		return out
	case sourceMap:
		return r.entries()
	case sourceAttributes:
		return crdt.Attributes(r.entries())
	case sourceBlockValues:
		return BlockValues(r.entries())
	default:
		r.fail("value tag %d", tag)
	}
	return nil
}

func readSourceAttr[T any](r *sourceReader, attr *Attr[T]) {
	switch state := attrState(r.byte()); state {
	case attrAbsent:
	case attrNull:
		*attr = Null[T]()
	case attrHeld:
		value, ok := r.value().(T)
		if !ok {
			r.fail("a held %T attribute holds a value of another kind", value)
			return
		}
		*attr = Some(value)
	default:
		r.fail("attribute state %d", state)
	}
}

func readSourceField[T any](r *sourceReader, name string, attr *Attr[T]) {
	if got := r.string(); got != name {
		r.fail("core field %q where %q belongs", got, name)
		return
	}
	readSourceAttr(r, attr)
}

func readSourceCore[I any](r *sourceReader, typ string, codecs map[string]attrCodec[I]) I {
	var core I
	if !r.presence() {
		return core
	}
	c, ok := codecs[typ]
	if !ok {
		r.fail("%q holds core fields, which its type has none of", typ)
		return core
	}
	if n := r.count(minSourceField); n != len(c.decls) {
		r.fail("%q holds %d core fields; its type has %d", typ, n, len(c.decls))
		return core
	}
	core, _ = c.visit(core, attrVisit{action: decodeSourceAttrs, sourceIn: r})
	return core
}
