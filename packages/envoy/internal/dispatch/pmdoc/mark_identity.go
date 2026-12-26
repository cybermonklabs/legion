package pmdoc

import (
	"encoding/binary"
	"math"
	"reflect"
	"slices"

	"github.com/reearth/ygo/crdt"
)

type markIdentity struct {
	key   string
	exact bool
}

func identityOf(mark Mark) markIdentity {
	b := identityWriter{exact: true}
	b.text(mark.Type)
	b.core(mark.Type, mark.Attrs.Core)
	b.carried(mark.Attrs.carried)
	return markIdentity{key: string(b.buf), exact: b.exact}
}

type identityWriter struct {
	buf   []byte
	exact bool
}

func (b *identityWriter) tag(tag byte) { b.buf = append(b.buf, tag) }

func (b *identityWriter) length(n int) { b.buf = binary.AppendUvarint(b.buf, uint64(n)) }

func (b *identityWriter) text(s string) {
	b.length(len(s))
	b.buf = append(b.buf, s...)
}

func (b *identityWriter) integer(n int64) { b.buf = binary.AppendVarint(b.buf, n) }

func (b *identityWriter) number(n float64) {
	switch {
	case n == 0:
		n = 0
	case math.IsNaN(n):
		n = math.NaN()
	}
	b.buf = binary.BigEndian.AppendUint64(b.buf, math.Float64bits(n))
}

func (b *identityWriter) flag(set bool) {
	if set {
		b.tag('h')
	} else {
		b.tag('-')
	}
}

type coreField interface {
	writeIdentity(*identityWriter) bool
}

func (a Attr[T]) writeIdentity(b *identityWriter) bool {
	b.flag(a.state == attrHeld)
	b.strict(a.value)
	return a.state == attrHeld || !reflect.ValueOf(&a.value).Elem().IsZero()
}

func (b *identityWriter) core(typ string, core CoreMarkAttrs) {
	if core == nil {
		b.tag('0')
		return
	}
	if codec, ok := markAttrCodecs[typ]; !ok || !codec.accepts(core) {
		b.unknown(core)
		return
	}
	value := reflect.ValueOf(core)
	start := len(b.buf)
	b.tag('c')
	set := false
	for field := range value.NumField() {
		set = value.Field(field).Interface().(coreField).writeIdentity(b) || set
	}
	if !set {
		b.buf = append(b.buf[:start], '0')
	}
}

func (b *identityWriter) carried(carried carriedAttrs) {
	names := make([]string, 0, len(carried))
	for name, value := range carried {
		if value != nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	b.length(len(names))
	for _, name := range names {
		b.text(name)
		b.loose(carried[name])
	}
}

func (b *identityWriter) loose(v any) {
	if n, ok := coreNumber(v); ok {
		b.tag('n')
		b.number(n)
		return
	}
	switch v := v.(type) {
	case []any:
		b.tag('l')
		b.length(len(v))
		for _, item := range v {
			b.loose(item)
		}
	case []string:
		b.tag('l')
		b.length(len(v))
		for _, item := range v {
			b.strict(item)
		}
	default:
		b.strict(v)
	}
}

func (b *identityWriter) strict(v any) {
	switch v := v.(type) {
	case nil:
		b.tag('z')
	case float64:
		b.tag('d')
		b.number(v)
	case float32:
		b.tag('f')
		b.number(float64(v))
	case []any:
		b.list('L', v == nil, len(v))
		for _, item := range v {
			b.strict(item)
		}
	case []float64:
		b.list('F', v == nil, len(v))
		for _, item := range v {
			b.number(item)
		}
	case map[string]any:
		writeEntries(b, 'm', v)
	case crdt.Attributes:
		writeEntries(b, 'a', v)
	case string:
		b.tag('s')
		b.text(v)
	case bool:
		b.tag('b')
		b.flag(v)
	case int:
		b.tag('i')
		b.integer(int64(v))
	case int64:
		b.tag('I')
		b.integer(v)
	case []string:
		b.list('S', v == nil, len(v))
		for _, item := range v {
			b.text(item)
		}
	case []byte:
		b.list('B', v == nil, len(v))
		b.buf = append(b.buf, v...)
	default:
		b.scalar(v)
	}
}

func (b *identityWriter) scalar(v any) {
	value := reflect.ValueOf(v)
	if path := value.Type().PkgPath(); path != "" && (path != yjsBigIntPackage || value.Type().Name() != "BigInt") {
		b.unknown(v)
		return
	}
	switch value.Kind() {
	case reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		b.typeOf(value)
		b.integer(value.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		b.typeOf(value)
		b.buf = binary.AppendUvarint(b.buf, value.Uint())
	default:
		b.unknown(v)
	}
}

const yjsBigIntPackage = "github.com/reearth/ygo/encoding"

func (b *identityWriter) typeOf(value reflect.Value) {
	b.tag('k')
	b.text(value.Type().PkgPath())
	b.text(value.Type().Name())
}

func (b *identityWriter) list(tag byte, isNil bool, n int) {
	b.tag(tag)
	b.flag(isNil)
	b.length(n)
}

func writeEntries[M ~map[string]any](b *identityWriter, tag byte, entries M) {
	b.list(tag, entries == nil, len(entries))
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		b.text(name)
		b.strict(entries[name])
	}
}

func (b *identityWriter) unknown(v any) {
	b.exact = false
	b.tag('?')
	b.text(reflect.TypeOf(v).String())
}

type keyedMark struct {
	Mark
	id    markIdentity
	keyed bool
}

func (m *keyedMark) identity() markIdentity {
	if !m.keyed {
		m.id, m.keyed = identityOf(m.Mark), true
	}
	return m.id
}

func keyedMarks(marks []Mark) []keyedMark {
	keyed := make([]keyedMark, len(marks))
	for i, mark := range marks {
		keyed[i].Mark = mark
	}
	return keyed
}

const scannedMarks = 16

type markLookup struct {
	marks []keyedMark
	keys  map[string]struct{}
}

func lookupOf(marks []keyedMark) markLookup {
	if len(marks) <= scannedMarks {
		return markLookup{marks: marks}
	}
	keys := make(map[string]struct{}, len(marks))
	for i := range marks {
		id := marks[i].identity()
		if !id.exact {
			return markLookup{marks: marks}
		}
		keys[id.key] = struct{}{}
	}
	return markLookup{marks: marks, keys: keys}
}

func (l markLookup) has(mark *keyedMark) bool {
	if l.keys != nil {
		if id := mark.identity(); id.exact {
			_, ok := l.keys[id.key]
			return ok
		}
	}
	for i := range l.marks {
		if sameMark(l.marks[i].Mark, mark.Mark) {
			return true
		}
	}
	return false
}
