package pmdoc

import (
	"encoding/binary"
	"math"
	"reflect"
	"slices"

	"github.com/reearth/ygo/crdt"
	yencoding "github.com/reearth/ygo/encoding"
)

// markIdentity is a mark's identity key. Two marks whose keys are both exact are equal under
// sameMark exactly when their keys are equal, so a lookup finds such a mark by its key alone. A
// mark holding a value of a kind no reader gives is keyed by that value's Go type, its key is not
// exact, and sameMark tells apart the marks under it.
type markIdentity struct {
	key   string
	exact bool
}

// identityOf writes each part of a mark that sameMark compares in one form for every pair that
// sameMark finds equal (attrs.go: comparableCore, equalAttr, sameAttrMap, sameCarriedValue,
// sameRawAttrValue, sameAttrNumber), each part tagged and each string prefixed with its length.
func identityOf(mark Mark) markIdentity {
	b := identityWriter{exact: true}
	b.text(mark.Type)
	b.core(mark.Attrs.Core)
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

// number writes n as sameAttrNumber compares it: -0 as 0, and every NaN as one.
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

func (b *identityWriter) stringAttr(a Attr[string]) {
	b.flag(a.state == attrHeld)
	b.text(a.value)
}

func (b *identityWriter) boolAttr(a Attr[bool]) {
	b.flag(a.state == attrHeld)
	b.flag(a.value)
}

// core writes a mark's typed fields as its type's equalMark compares them. A core whose every field
// is unheld and empty, as its type's zero value is, is written as no core, since comparableCore
// finds a nil core equal to it; a mark's type decides its core's type (markAttrCodecs), so two
// such cores never differ in type.
func (b *identityWriter) core(core CoreMarkAttrs) {
	var tag byte
	var texts []Attr[string]
	var flags []Attr[bool]
	switch core := core.(type) {
	case nil:
	case LinkAttrs:
		tag, texts = 'L', []Attr[string]{core.Href, core.Title}
	case StrongAttrs:
		tag, texts = 'S', []Attr[string]{core.Marker}
	case EmphasisAttrs:
		tag, texts = 'E', []Attr[string]{core.Marker}
	case RecordMarkAttrs:
		tag, texts = 'R', []Attr[string]{core.ID, core.By}
	case SuggestionMarkAttrs:
		tag = 'P'
		texts = []Attr[string]{core.ID, core.Kind, core.By, core.Content, core.Status, core.CreatedAt,
			core.RunID, core.FocusAreaID, core.FocusAreaName, core.AgentID, core.ProposalID,
			core.DebugAutoFixedQuotesReason}
		flags = []Attr[bool]{core.Provisional, core.Orchestrator, core.DebugAutoFixedQuotes}
	default:
		b.unknown(core)
		return
	}
	if !slices.ContainsFunc(texts, setAttr) && !slices.ContainsFunc(flags, setAttr) {
		b.tag('0')
		return
	}
	b.tag(tag)
	for _, field := range texts {
		b.stringAttr(field)
	}
	for _, field := range flags {
		b.boolAttr(field)
	}
}

// setAttr reports whether a differs from an absent field under equalAttr.
func setAttr[T comparable](a Attr[T]) bool {
	var zero T
	return a.state == attrHeld || a.value != zero
}

// carried writes a mark's unrecognized values as sameAttrMap compares them with sameCarriedValue:
// a nil value is written as no value, since it equals an absent one.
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

// loose writes v as sameCarriedValue compares it: a number by its value whatever its Go type, and
// a list of any or of strings element by element, a nil list as an empty one.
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

// strict writes v as sameRawAttrValue compares it: by its Go type and value, a nil list or map
// apart from an empty one, and a map with every key it holds, nil values included.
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
	case yencoding.BigInt:
		b.tag('G')
		b.integer(int64(v))
	case []string:
		b.list('S', v == nil, len(v))
		for _, item := range v {
			b.text(item)
		}
	case []byte:
		b.list('B', v == nil, len(v))
		b.buf = append(b.buf, v...)
	default:
		b.unknown(v)
	}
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

// keyedMark is a mark with its identity key made at most once, however many lookups file or seek it.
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

// scannedMarks is the most marks a markLookup scans as containsSameMark does: below it a scan is
// cheaper than keying the marks, and a text is rarely under more marks than that.
const scannedMarks = 16

// markLookup answers containsSameMark for one list of marks, read for each mark of another list.
// A list longer than scannedMarks is filed by identity key: a mark whose key is exact is found by
// its key alone, and one whose key is not among the distinct marks filed under that key, by
// sameMark.
type markLookup struct {
	scanned []keyedMark
	filed   bool
	keys    map[string]struct{}
	inexact map[string][]Mark
}

func lookupOf(marks []keyedMark) markLookup {
	if len(marks) <= scannedMarks {
		return markLookup{scanned: marks}
	}
	lookup := markLookup{filed: true, keys: make(map[string]struct{}, len(marks))}
	for i := range marks {
		id := marks[i].identity()
		switch {
		case id.exact:
			lookup.keys[id.key] = struct{}{}
		case !containsSameMark(lookup.inexact[id.key], marks[i].Mark):
			if lookup.inexact == nil {
				lookup.inexact = make(map[string][]Mark)
			}
			lookup.inexact[id.key] = append(lookup.inexact[id.key], marks[i].Mark)
		}
	}
	return lookup
}

// has reports what containsSameMark reports for the looked-up list and mark.
func (l markLookup) has(mark *keyedMark) bool {
	if !l.filed {
		for i := range l.scanned {
			if sameMark(l.scanned[i].Mark, mark.Mark) {
				return true
			}
		}
		return false
	}
	id := mark.identity()
	if id.exact {
		_, ok := l.keys[id.key]
		return ok
	}
	return containsSameMark(l.inexact[id.key], mark.Mark)
}
