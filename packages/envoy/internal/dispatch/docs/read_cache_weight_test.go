package docs

import (
	"cmp"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/reearth/ygo/crdt"
)

// A cached read's weight is what the cache's budget counts it as, so for every shape of document
// it is within a stated factor of the heap the read holds: a table whose header cells are long,
// which every cell's position points into; a wide table, whose row's cells every cell's position
// shares; a table of many rows, whose block lists every block it holds; a deep document, whose
// every block's path repeats the blocks above it; prose, a block a line; and a document of ask
// blocks, whose read keeps the tree it was rendered from (documentRead.tree). The heap the read
// holds is counted from the read's own object graph (heapHeldBy), not read from the process's heap
// statistics, so no collection and no other goroutine of the test binary changes it. The weight
// may fall short of that count only by parts of an attribute map that it does not charge, such as
// the scalars the map's values box (minWeightToHeap). It counts a string at each part of the read
// that holds it, where the count takes each byte once, and a part several share once, so it
// overcounts by at most a quarter (maxWeightToHeap); a part counted for each sharer, such as a
// row's cells counted for each cell, passes that.
func TestADocumentReadWeighsAboutTheHeapItHolds(t *testing.T) {
	t.Parallel()
	const minWeightToHeap, maxWeightToHeap = 0.97, 1.25
	for _, shape := range []struct{ name, markdown string }{
		{"a table whose header cells are long", longHeaderTable()},
		{"a wide table", wideTable()},
		{"a table of many rows", manyRowTable()},
		{"a deep document", strings.Repeat("> ", 90) + "deep\n"},
		{"prose", prose()},
		{"ask blocks", askBlocks()},
	} {
		t.Run(shape.name, func(t *testing.T) {
			read := buildTestDocumentRead(t, newProofHistory(t, 1).write(shape.markdown))
			held := heapHeldBy(t, read)
			ratio := float64(read.weight) / float64(held)
			t.Logf("weight %d B, heap held %d B (weight %.2fx the heap)", read.weight, held, ratio)
			if ratio < minWeightToHeap || ratio > maxWeightToHeap {
				t.Errorf("weight %d B is %.2fx the %d B the read holds, want %.2fx to %.2fx", read.weight, ratio, held, minWeightToHeap, maxWeightToHeap)
			}
		})
	}
}

// heapHeldBy is the heap that root's object graph holds: the bytes of each object a pointer, a
// string, a slice or an interface of the graph names, each byte once however many of them name it,
// and the storage of each map, which nothing of the graph names (mapStorage). It knows nothing of
// what the graph's types mean, so a part a read comes to hold is counted without a change here, and
// it fails t at a kind whose size it cannot read: a func, a channel or an unsafe pointer. Like the
// weight, it leaves out the allocator's rounding of each object to its size class.
func heapHeldBy(t *testing.T, root any) int64 {
	t.Helper()
	walk := heapWalk{t: t, visited: make(map[heapVisit]bool)}
	walk.value(reflect.ValueOf(root))
	return walk.held()
}

// mapStorage is the most storage Go's map gives n entries of typ: one group of eight slots for up
// to eight entries, and past that a table that has just doubled, 7/16 full, so 16/7 slots an
// entry. Each slot holds a key, an element and the slot's control byte.
func mapStorage(typ reflect.Type, n int) int64 {
	if n == 0 {
		return 0
	}
	slot := reflect.StructOf([]reflect.StructField{{Name: "Key", Type: typ.Key()}, {Name: "Elem", Type: typ.Elem()}})
	slots := int64(8)
	if n > 8 {
		slots = int64(n) * 16 / 7
	}
	return slots * (int64(slot.Size()) + 1)
}

type heapWalk struct {
	t       *testing.T
	spans   []heapSpan
	maps    int64
	visited map[heapVisit]bool
}

// heapSpan is the bytes from to to of an object the graph names.
type heapSpan struct{ from, to uintptr }

// heapVisit is a part of the graph walked once: what is at an address, read as a type, n of them.
type heapVisit struct {
	at  uintptr
	typ reflect.Type
	n   int
}

func (w *heapWalk) held() int64 {
	slices.SortFunc(w.spans, func(a, b heapSpan) int { return cmp.Compare(a.from, b.from) })
	held, end := w.maps, uintptr(0)
	for _, span := range w.spans {
		if from := max(span.from, end); span.to > from {
			held += int64(span.to - from)
			end = span.to
		}
	}
	return held
}

// first is whether this is the walk's first visit of n of typ at at.
func (w *heapWalk) first(at unsafe.Pointer, typ reflect.Type, n int) bool {
	visit := heapVisit{at: uintptr(at), typ: typ, n: n}
	if w.visited[visit] {
		return false
	}
	w.visited[visit] = true
	return true
}

func (w *heapWalk) span(at unsafe.Pointer, size uintptr) {
	if size > 0 {
		w.spans = append(w.spans, heapSpan{from: uintptr(at), to: uintptr(at) + size})
	}
}

// value walks what v holds. Every struct and interface it meets is addressable, where the graph
// stores it or in a copy of a map's entry, so a struct's unexported fields are read through their
// addresses and an interface's box through its data word.
func (w *heapWalk) value(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		w.span(unsafe.Pointer(unsafe.StringData(v.String())), uintptr(v.Len()))
	case reflect.Pointer:
		if !v.IsNil() && w.first(v.UnsafePointer(), v.Type().Elem(), 1) {
			w.span(v.UnsafePointer(), v.Type().Elem().Size())
			w.value(v.Elem())
		}
	case reflect.Slice:
		if v.Cap() > 0 && w.first(v.UnsafePointer(), v.Type().Elem(), v.Cap()) {
			w.span(v.UnsafePointer(), uintptr(v.Cap())*v.Type().Elem().Size())
			whole := v.Slice(0, v.Cap())
			for index := range whole.Len() {
				w.value(whole.Index(index))
			}
		}
	case reflect.Array:
		for index := range v.Len() {
			w.value(v.Index(index))
		}
	case reflect.Struct:
		for index := range v.NumField() {
			field := v.Field(index)
			w.value(reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem())
		}
	case reflect.Map:
		if v.IsNil() || !w.first(v.UnsafePointer(), v.Type(), 1) {
			return
		}
		w.maps += mapStorage(v.Type(), v.Len())
		key, elem := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		for entries := v.MapRange(); entries.Next(); {
			key.SetIterKey(entries)
			elem.SetIterValue(entries)
			w.value(key)
			w.value(elem)
		}
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		held := v.Elem()
		if inInterfaceWord(held.Type()) {
			copied := reflect.New(held.Type()).Elem()
			copied.Set(held)
			w.value(copied)
			return
		}
		box := (*[2]unsafe.Pointer)(v.Addr().UnsafePointer())[1]
		if w.first(box, held.Type(), 1) {
			w.span(box, held.Type().Size())
			w.value(reflect.NewAt(held.Type(), box).Elem())
		}
	case reflect.Chan, reflect.Func, reflect.UnsafePointer:
		if !v.IsNil() {
			w.t.Fatalf("the read holds a %s, whose heap the walk cannot count", v.Type())
		}
	}
}

// inInterfaceWord is whether Go keeps a value of typ in an interface's data word itself, rather
// than in a box the word points to: a pointer-shaped type, or an array of one or a struct of one
// field of such a type.
func inInterfaceWord(typ reflect.Type) bool {
	switch typ.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		return true
	case reflect.Array:
		return typ.Len() == 1 && inInterfaceWord(typ.Elem())
	case reflect.Struct:
		return typ.NumField() == 1 && inInterfaceWord(typ.Field(0).Type)
	}
	return false
}

// buildTestDocumentRead builds a read as a cold read does: it decodes a fresh document from
// state and folds its tree. The decoded document holds its own strings, not the markdown's.
func buildTestDocumentRead(t *testing.T, state []byte) *documentRead {
	t.Helper()
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatalf("decode the stored state: %v", err)
	}
	fold, err := foldLoaded("artifact", LoadedDocument{Doc: doc, Stamp: DocumentStamp{Version: 1, Row: "1"}})
	if fold.treeErr != nil {
		t.Fatalf("read the tree: %v", fold.treeErr)
	}
	if err != nil {
		t.Fatalf("build the read: %v", err)
	}
	return fold.read
}

// longHeaderTable is a table of eight columns whose header cells hold about 28 KiB of text each.
func longHeaderTable() string {
	var b strings.Builder
	b.WriteString("|")
	for range 8 {
		b.WriteString(" " + strings.Repeat("header ", 4<<10) + "|")
	}
	b.WriteString("\n|" + strings.Repeat(" - |", 8) + "\n|" + strings.Repeat(" cell |", 8) + "\n")
	return b.String()
}

// manyRowTable is a table of four columns and 2,000 body rows.
func manyRowTable() string {
	return "| a | b | c | d |\n| - | - | - | - |\n" + strings.Repeat("| w | x | y | z |\n", 2_000)
}

// prose is a thousand headings, each over one paragraph.
func prose() string {
	var b strings.Builder
	for index := range 1_000 {
		fmt.Fprintf(&b, "## Heading %d\n\nA paragraph of prose under heading %d.\n\n", index, index)
	}
	return b.String()
}

// askBlocks is five hundred ask blocks, each a question and two options.
func askBlocks() string {
	var b strings.Builder
	for index := range 500 {
		fmt.Fprintf(&b, ":::ask{#ask-%d urgency=\"med\" multiple=\"false\"}\nWhich way does part %d go?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n\n", index, index)
	}
	return b.String()
}

// wideTable is a table of one header row and one body row of 1,000 cells each.
func wideTable() string {
	var b strings.Builder
	b.WriteString("|")
	for index := range 1_000 {
		fmt.Fprintf(&b, " h%d |", index)
	}
	b.WriteString("\n|" + strings.Repeat(" - |", 1_000) + "\n|")
	for index := range 1_000 {
		fmt.Fprintf(&b, " cell %d |", index)
	}
	b.WriteString("\n")
	return b.String()
}
