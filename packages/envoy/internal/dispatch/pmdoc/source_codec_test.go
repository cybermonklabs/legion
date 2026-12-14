package pmdoc

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
)

// TestSourceCodecPreservesActualInput holds DecodeSource(EncodeSource(tree)) to tree under
// sourceDifference, an oracle of its own: Node equality, Node.JSON and TokenJSON each equate
// values a source must keep apart.
func TestSourceCodecPreservesActualInput(t *testing.T) {
	t.Parallel()
	cases, err := sourceCodecCases()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			requireSourceRoundTrip(t, c.tree)
		})
	}

	t.Run("browser fixtures read from Yjs", func(t *testing.T) {
		t.Parallel()
		for _, fx := range loadFixtures(t) {
			doc := crdt.New()
			if err := crdt.ApplyUpdateV1(doc, fx.YjsUpdateV1, nil); err != nil {
				t.Fatalf("%s: apply the fixture's update: %v", fx.Name, err)
			}
			tree, err := Read(doc.GetXmlFragment("prosemirror"))
			if err != nil {
				t.Fatalf("%s: read the fixture: %v", fx.Name, err)
			}
			t.Run(fx.Name, func(t *testing.T) { requireSourceRoundTrip(t, tree) })
		}
	})

	t.Run("unrepresentable values", func(t *testing.T) {
		t.Parallel()
		type row struct {
			name string
			tree *Node
		}
		rows := []row{
			{"no tree", nil},
			{"a nil child", &Node{Type: "doc", Children: []*Node{nil}}},
			{"a nil pointer value", &Node{Type: "paragraph", Attrs: Attrs{carried: carriedAttrs{"k": (*int)(nil)}}}},
			{"a core struct of another node type", &Node{Type: "heading", Attrs: Attrs{Core: ListItemAttrs{}}}},
			{"a core struct on a node type without core fields", &Node{Type: "paragraph", Attrs: Attrs{Core: HeadingAttrs{}}}},
			{"a pointer to a core struct", &Node{Type: "heading", Attrs: Attrs{Core: &HeadingAttrs{}}}},
			{"a mark core struct of another mark type", &Node{Type: "text", Text: "x", Marks: []Mark{{Type: "strong", Attrs: MarkAttrs{Core: LinkAttrs{}}}}}},
		}
		for _, value := range tokenValueCases() {
			if holdsOnlySourceKinds(value.value) {
				continue
			}
			onNode, onMark := tokenValueTrees(value.key, value.value)
			rows = append(rows, row{value.name + " on a node", onNode}, row{value.name + " on a mark", onMark})
		}
		for _, row := range rows {
			if encoded, err := EncodeSource(row.tree); !errors.Is(err, ErrSourceCodec) || encoded != nil {
				t.Errorf("%s: EncodeSource = %q, %v; want no bytes and ErrSourceCodec", row.name, encoded, err)
			}
		}
	})

	t.Run("malformed sources", func(t *testing.T) {
		t.Parallel()
		const header = "proof-source\x00\x01"
		// node is a source node of type typ with each later part as given, in the wire's order.
		node := func(typ, blockID, core, block, carried, marks, children string) string {
			return string(rune(len(typ))) + typ + "\x00" + blockID + core + block + carried + marks + children
		}
		empty := node("", "\x00", "\x00", "\x00", "\x00", "\x00", "\x00")
		carried := func(entries string) string {
			return header + node("", "\x00", "\x00", "\x00", "\x01"+entries, "\x00", "\x00")
		}
		heading := func(fields string) string {
			return header + node("heading", "\x00", "\x01\x02"+fields, "\x00", "\x00", "\x00", "\x00")
		}
		// Each row's good source differs from its bad one only where the row names, and decodes.
		for _, row := range []struct{ name, good, bad string }{
			{"no input", header + empty, ""},
			{"another format's header", header + empty, "proof-sourcf\x00\x01" + empty},
			{"no header", header + empty, empty},
			{"an unknown revision", header + empty, "proof-source\x00\x02" + empty},
			{"revision 0", header + empty, "proof-source\x00\x00" + empty},
			{"a revision varint past its shortest form", header + empty, "proof-source\x00\x81\x00" + empty},
			{"no tree after the header", header + empty, header},
			{"a byte after the tree", header + empty, header + empty + "\x00"},
			{"a string longer than the input", header + node("ab", "\x00", "\x00", "\x00", "\x00", "\x00", "\x00"), header + "\x05ab"},
			{"more children than the input holds", header + node("", "\x00", "\x00", "\x00", "\x00", "\x00", "\x01\x00"), header + node("", "\x00", "\x00", "\x00", "\x00", "\x00", "\x01\xff\x01")},
			{"a presence byte of 2", header + empty, header + node("", "\x00", "\x00", "\x00", "\x02", "\x00", "\x00")},
			{"an attribute state of 3", header + node("", "\x01", "\x00", "\x00", "\x00", "\x00", "\x00"), header + node("", "\x03", "\x00", "\x00", "\x00", "\x00", "\x00")},
			{"a held block id that is no string", header + node("", "\x02\x02\x01b", "\x00", "\x00", "\x00", "\x00", "\x00"), header + node("", "\x02\x04\x01", "\x00", "\x00", "\x00", "\x00", "\x00")},
			{"a held block id that is nil", header + node("", "\x02\x02\x00", "\x00", "\x00", "\x00", "\x00", "\x00"), header + node("", "\x02\x00", "\x00", "\x00", "\x00", "\x00", "\x00")},
			{"value tag 15", carried("\x01\x01k\x0e\x00"), carried("\x01\x01k\x0f\x00")},
			{"value tag 255", carried("\x01\x01k\x00"), carried("\x01\x01k\xff")},
			{"a bool byte of 2", carried("\x01\x01k\x01\x01"), carried("\x01\x01k\x01\x02")},
			{"map keys out of order", carried("\x02\x01a\x00\x01b\x00"), carried("\x02\x01b\x00\x01a\x00")},
			{"a key twice", carried("\x02\x01a\x00\x01b\x00"), carried("\x02\x01a\x00\x01a\x00")},
			{"a signed varint past 64 bits", carried("\x01\x01k\x04\xff\xff\xff\xff\xff\xff\xff\xff\xff\x01"), carried("\x01\x01k\x04\xff\xff\xff\xff\xff\xff\xff\xff\xff\x7f")},
			{"a truncated float64", carried("\x01\x01k\x07\x00\x00\x00\x00\x00\x00\x00\x00"), carried("\x01\x01k\x07\x00\x00\x00")},
			{"more floats than the input holds", carried("\x01\x01k\x0b\x01\x01\x00\x00\x00\x00\x00\x00\x00\x00"), carried("\x01\x01k\x0b\x01\x02\x00\x00\x00\x00\x00\x00\x00\x00")},
			{"core fields on a node type without any", header + node("paragraph", "\x00", "\x00", "\x00", "\x00", "\x00", "\x00"), header + node("paragraph", "\x00", "\x01\x00", "\x00", "\x00", "\x00", "\x00")},
			{"too few core fields", heading("\x02id\x00\x05level\x00"), header + node("heading", "\x00", "\x01\x01\x02id\x00", "\x00", "\x00", "\x00", "\x00")},
			{"core fields out of their order", heading("\x02id\x00\x05level\x00"), heading("\x05level\x00\x02id\x00")},
			{"a held core field of another kind", heading("\x02id\x00\x05level\x02\x07\x00\x00\x00\x00\x00\x00\x00\x40"), heading("\x02id\x00\x05level\x02\x02\x01x")},
			{"a held core field that is nil", heading("\x02id\x00\x05level\x01"), heading("\x02id\x00\x05level\x02\x00")},
		} {
			if _, err := DecodeSource([]byte(row.good)); err != nil {
				t.Errorf("%s: the well-formed neighbour %q is refused: %v", row.name, row.good, err)
			}
			if tree, err := DecodeSource([]byte(row.bad)); !errors.Is(err, ErrSourceCodec) || tree != nil {
				t.Errorf("%s: DecodeSource(%q) = %v, %v; want no tree and ErrSourceCodec", row.name, row.bad, tree, err)
			}
		}
	})

	t.Run("truncated sources", func(t *testing.T) {
		t.Parallel()
		values := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Attrs: Attrs{BlockID: Some("p"), carried: sourceTestValues()}}}}
		encoded, err := EncodeSource(values)
		if err != nil {
			t.Fatal(err)
		}
		for end := range len(encoded) {
			if tree, err := DecodeSource(encoded[:end]); !errors.Is(err, ErrSourceCodec) || tree != nil {
				t.Fatalf("the source's first %d of %d bytes decode as %v, %v; want no tree and ErrSourceCodec", end, len(encoded), tree, err)
			}
		}
	})

	t.Run("revision 1 wire", func(t *testing.T) {
		t.Parallel()
		tree := &Node{
			Type: "paragraph",
			Attrs: Attrs{BlockID: Some("p"), carried: carriedAttrs{
				"b": encoding.BigInt(-2), "f": math.Copysign(0, -1), "k": int64(-1),
			}},
			Children: []*Node{{Type: "text", Text: "hi", Marks: []Mark{{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("_")}}}}}},
		}
		want := "proof-source\x00\x01" +
			"\x09paragraph" + "\x00" + "\x02\x02\x01p" + "\x00" + "\x00" +
			"\x01\x03" + "\x01b\x05\x03" + "\x01f\x07\x00\x00\x00\x00\x00\x00\x00\x80" + "\x01k\x04\x01" +
			"\x00" + "\x01\x01" +
			"\x04text" + "\x02hi" + "\x00" + "\x00" + "\x00" + "\x00" +
			"\x01\x01" + "\x06strong" + "\x01\x01\x06marker\x02\x02\x01_" + "\x00" +
			"\x00"
		encoded, err := EncodeSource(tree)
		if err != nil {
			t.Fatal(err)
		}
		if string(encoded) != want {
			t.Errorf("EncodeSource =\n%q\nwant revision 1's\n%q", encoded, want)
		}
		decoded, err := DecodeSource([]byte(want))
		if err != nil {
			t.Fatal(err)
		}
		if diff := sourceDifference(tree, decoded); diff != "" {
			t.Errorf("revision 1's bytes decode differently: %s", diff)
		}
	})
}

// FuzzSourceCodec holds every input DecodeSource accepts to the bytes EncodeSource writes for the
// tree it decodes, and that tree to its own round trip through the codec; DecodeSource answers
// every other input with ErrSourceCodec.
func FuzzSourceCodec(f *testing.F) {
	cases, err := sourceCodecCases()
	if err != nil {
		f.Fatal(err)
	}
	for _, c := range cases {
		encoded, err := EncodeSource(c.tree)
		if err != nil {
			f.Fatalf("%s: EncodeSource: %v", c.name, err)
		}
		f.Add(encoded)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		tree, err := DecodeSource(data)
		if err != nil {
			if !errors.Is(err, ErrSourceCodec) || tree != nil {
				t.Fatalf("DecodeSource = %v, %v; want no tree and ErrSourceCodec", tree, err)
			}
			return
		}
		encoded, err := EncodeSource(tree)
		if err != nil {
			t.Fatalf("EncodeSource of a decoded tree: %v", err)
		}
		if !bytes.Equal(encoded, data) {
			t.Fatalf("a tree decoded from\n%q\nencodes as\n%q", data, encoded)
		}
		again, err := DecodeSource(encoded)
		if err != nil {
			t.Fatalf("DecodeSource of its own encoding: %v", err)
		}
		if diff := sourceDifference(tree, again); diff != "" {
			t.Fatalf("a decoded tree's round trip differs: %s", diff)
		}
	})
}

func requireSourceRoundTrip(t *testing.T, tree *Node) {
	t.Helper()
	encoded, err := EncodeSource(tree)
	if err != nil {
		t.Fatalf("EncodeSource: %v", err)
	}
	decoded, err := DecodeSource(encoded)
	if err != nil {
		t.Fatalf("DecodeSource of its own encoding: %v", err)
	}
	if diff := sourceDifference(tree, decoded); diff != "" {
		t.Fatalf("the decoded tree differs from the input: %s", diff)
	}
	// Equal bytes again prove determinism only: a lossy encoder writes its loss again too.
	again, err := EncodeSource(decoded)
	if err != nil {
		t.Fatalf("EncodeSource of the decoded tree: %v", err)
	}
	if !bytes.Equal(again, encoded) {
		t.Errorf("the decoded tree encodes as\n%q\nwant\n%q", again, encoded)
	}
	clear(encoded)
	if diff := sourceDifference(tree, decoded); diff != "" {
		t.Errorf("clearing the source changed the tree decoded from it: %s", diff)
	}
}

// sourceDifference is where got first differs from want, or "" where it does not differ at all:
// in a value's concrete type, the nilness of a pointer, interface, map or slice, a length, a map
// key, an unexported field (an attribute's absent, null or held state among them) or a float's
// IEEE bits, at any depth. got shares no node, map or array with want, since a decoded tree owns
// all it holds.
func sourceDifference(want, got *Node) string {
	return strictDifference("tree", reflect.ValueOf(&want).Elem(), reflect.ValueOf(&got).Elem())
}

func strictDifference(path string, want, got reflect.Value) string {
	if want.Type() != got.Type() {
		return fmt.Sprintf("%s is a %v, want a %v", path, got.Type(), want.Type())
	}
	switch want.Kind() {
	case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice:
		if want.IsNil() != got.IsNil() {
			return fmt.Sprintf("%s: nil is %t, want %t", path, got.IsNil(), want.IsNil())
		}
		if want.IsNil() {
			return ""
		}
	}
	switch want.Kind() {
	case reflect.Interface:
		return strictDifference(path, want.Elem(), got.Elem())
	case reflect.Pointer:
		if want.Pointer() == got.Pointer() {
			return path + " is the input's own pointer"
		}
		return strictDifference(path, want.Elem(), got.Elem())
	case reflect.Struct:
		want, got = addressableCopy(want), addressableCopy(got)
		for i := range want.NumField() {
			field := path + "." + want.Type().Field(i).Name
			if diff := strictDifference(field, exposedField(want.Field(i)), exposedField(got.Field(i))); diff != "" {
				return diff
			}
		}
	case reflect.Map:
		if want.Pointer() == got.Pointer() {
			return path + " is the input's own map"
		}
		if want.Len() != got.Len() {
			return fmt.Sprintf("%s holds %d entries, want %d", path, got.Len(), want.Len())
		}
		keys := want.MapKeys()
		slices.SortFunc(keys, func(a, b reflect.Value) int { return strings.Compare(a.String(), b.String()) })
		for _, key := range keys {
			value := got.MapIndex(key)
			if !value.IsValid() {
				return fmt.Sprintf("%s has no key %q", path, key.String())
			}
			if diff := strictDifference(fmt.Sprintf("%s[%q]", path, key.String()), want.MapIndex(key), value); diff != "" {
				return diff
			}
		}
	case reflect.Slice:
		if want.Len() != got.Len() {
			return fmt.Sprintf("%s holds %d items, want %d", path, got.Len(), want.Len())
		}
		if want.Len() > 0 && want.Pointer() == got.Pointer() {
			return path + " is the input's own array"
		}
		for i := range want.Len() {
			if diff := strictDifference(fmt.Sprintf("%s[%d]", path, i), want.Index(i), got.Index(i)); diff != "" {
				return diff
			}
		}
	case reflect.Float32, reflect.Float64:
		if w, g := floatBits(want), floatBits(got); w != g {
			return fmt.Sprintf("%s has bits %#x, want %#x", path, g, w)
		}
	case reflect.String:
		if want.String() != got.String() {
			return fmt.Sprintf("%s is %q, want %q", path, got.String(), want.String())
		}
	case reflect.Bool:
		if want.Bool() != got.Bool() {
			return fmt.Sprintf("%s is %t, want %t", path, got.Bool(), want.Bool())
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if want.Int() != got.Int() {
			return fmt.Sprintf("%s is %d, want %d", path, got.Int(), want.Int())
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if want.Uint() != got.Uint() {
			return fmt.Sprintf("%s is %d, want %d", path, got.Uint(), want.Uint())
		}
	default:
		return fmt.Sprintf("%s is a %v, which the oracle does not compare", path, want.Kind())
	}
	return ""
}

// addressableCopy is v, or a copy of it that can be addressed: exposedField and floatBits read
// memory.
func addressableCopy(v reflect.Value) reflect.Value {
	if v.CanAddr() {
		return v
	}
	c := reflect.New(v.Type()).Elem()
	c.Set(v)
	return c
}

// exposedField is a field of an addressable struct, readable whether exported or not.
func exposedField(field reflect.Value) reflect.Value {
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
}

// floatBits is a float's IEEE bits as memory holds them: reflect's Float converts a float32 to a
// float64, which can change a NaN's bits.
func floatBits(v reflect.Value) uint64 {
	v = addressableCopy(v)
	if v.Kind() == reflect.Float32 {
		return uint64(*(*uint32)(unsafe.Pointer(v.UnsafeAddr())))
	}
	return *(*uint64)(unsafe.Pointer(v.UnsafeAddr()))
}

// holdsOnlySourceKinds reports whether value is made only of the kinds a source keeps: those the
// pinned ygo Any decoder yields, and the int, []string, []float64, crdt.Attributes and BlockValues
// of server-local values.
func holdsOnlySourceKinds(value any) bool {
	switch v := value.(type) {
	case nil, bool, string, int, int64, encoding.BigInt, float32, float64, []byte, []string, []float64:
		return true
	case []any:
		return !slices.ContainsFunc(v, func(item any) bool { return !holdsOnlySourceKinds(item) })
	case map[string]any:
		return !slices.ContainsFunc(slices.Collect(maps.Values(v)), func(item any) bool { return !holdsOnlySourceKinds(item) })
	case crdt.Attributes:
		return holdsOnlySourceKinds(map[string]any(v))
	case BlockValues:
		return holdsOnlySourceKinds(map[string]any(v))
	}
	return false
}

type sourceCodecCase struct {
	name string
	tree *Node
}

// sourceCodecCases is every tree the codec test and the fuzz seeds hold to a round trip.
func sourceCodecCases() ([]sourceCodecCase, error) {
	text := func(s string, marks ...Mark) *Node { return &Node{Type: "text", Text: s, Marks: marks} }
	doc := func(children ...*Node) *Node { return &Node{Type: "doc", Children: children} }
	paragraph := func(attrs Attrs, children ...*Node) *Node {
		return &Node{Type: "paragraph", Attrs: attrs, Children: children}
	}
	negativeZero := math.Copysign(0, -1)
	values := sourceTestValues()
	tokenless := doc(
		&Node{Type: "future_block", Attrs: Attrs{BlockID: Some("f1"), carried: carriedAttrs{"future": "kept"}}, Children: []*Node{paragraph(Attrs{})}},
		&Node{Type: "paragraph", Marks: []Mark{{Type: "strong"}}},
		&Node{Type: "bullet_list"},
		&Node{Type: "paragraph", Attrs: Attrs{Block: BlockValues{"x": int64(1)}}},
	)
	if _, err := EncodeTokenJSON(tokenless, nil); err == nil {
		return nil, errors.New("the tokenless tree has a token")
	}
	cases := []sourceCodecCase{
		{"zero node", &Node{}},
		{"empty document", &Node{Type: "doc"}},
		{"document holding empty lists", &Node{Type: "doc", Marks: []Mark{}, Children: []*Node{}}},
		{"block ids", doc(
			paragraph(Attrs{}, text("absent")),
			paragraph(Attrs{BlockID: Null[string]()}, text("null")),
			paragraph(Attrs{BlockID: Some("")}, text("empty")),
			paragraph(Attrs{BlockID: Some("b-7f3a9c2e-0d41-4b8e-9a51-3c6e2d1f0a99")}, text("full")),
			paragraph(Attrs{carried: carriedAttrs{BlockIDAttr: 7.5}}, text("malformed")),
			paragraph(Attrs{BlockID: Some("b1"), carried: carriedAttrs{BlockIDAttr: int64(7)}}, text("shadowed")),
			&Node{Type: "ask", Attrs: Attrs{BlockID: Some("ask-1"), Block: BlockValues{"urgency": "high"}}, Children: []*Node{
				paragraph(Attrs{BlockID: Some("ask-1-p")}, text("typed")),
			}},
		)},
		{"core numbers kept to the bit", doc(
			&Node{Type: "heading", Attrs: Attrs{Core: HeadingAttrs{Level: Some(math.Float64frombits(0x7ff0000000000001))}}},
			&Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(negativeZero), Spread: Null[bool]()}}},
			&Node{Type: "table_cell", Attrs: Attrs{Core: TableCellAttrs{
				Colspan: Some(math.Inf(1)), Rowspan: Some(math.Inf(-1)),
				Colwidth: Some([]float64{math.Float64frombits(0xfff8000000000abc), negativeZero, 5e-324, math.MaxFloat64}),
			}}},
			&Node{Type: "table_header", Attrs: Attrs{Core: TableCellAttrs{Colwidth: Some([]float64(nil))}}},
			&Node{Type: "table_cell", Attrs: Attrs{Core: TableCellAttrs{Colwidth: Some([]float64{})}}},
		)},
		{"carried values beside the typed fields they shadow", doc(
			&Node{Type: "heading", Attrs: Attrs{BlockID: Some("h1"), Core: HeadingAttrs{Level: Some(2.0)}, carried: carriedAttrs{"level": "two", "id": nil}}},
			&Node{Type: "list_item", Attrs: Attrs{Core: ListItemAttrs{Checked: Null[bool]()}, carried: carriedAttrs{"checked": "yes"}}},
			paragraph(Attrs{}, text("link",
				Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://a.example")}, carried: carriedAttrs{"href": int64(7), "title": []any{"t"}}}},
				Mark{Type: "proofSuggestion", Attrs: MarkAttrs{Core: SuggestionMarkAttrs{ID: Some("s1")}, carried: carriedAttrs{"kind": 3.0}}},
			)),
		)},
		{"block values", doc(&Node{Type: "ask", Attrs: Attrs{BlockID: Some("ask-2"), Block: BlockValues{
			"selected": []string{"a", "b"}, "answer": "Yes", "state": "answered", "multiple": true, "urgency": nil,
			"shaped": []string(nil), "copied_from": "", "answered_by": "user:a",
			"nested": BlockValues{"inner": BlockValues{}, "none": BlockValues(nil), "refs": []string{}},
		}}, Children: []*Node{paragraph(Attrs{}, text("Which?"))}})},
		{"every value kind on a node", doc(paragraph(Attrs{BlockID: Some("p"), carried: values}, text("x")))},
		{"every value kind on a mark", doc(paragraph(Attrs{}, text("x",
			Mark{Type: "futureMark", Attrs: MarkAttrs{carried: values}},
			Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}, carried: values}},
		)))},
		{"every value kind in typed block values", doc(&Node{Type: "ask", Attrs: Attrs{BlockID: Some("a1"), Block: BlockValues(values)}})},
		{"marker-looking payloads", doc(paragraph(Attrs{carried: carriedAttrs{
			"$type":     "BigInt",
			"__proto__": map[string]any{"$bigint": "9007199254740993"},
			"tagged":    map[string]any{"tag": int64(5), "value": int64(7)},
			"source":    "proof-source\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00",
			"nan":       "NaN",
			"infinity":  map[string]any{"$float64": "Infinity"},
			"\x00":      []any{"\x05", []byte("proof-source\x00\x01")},
		}}, text("proof-source\x00\x01\x09paragraph")))},
		{"tokenless tree", tokenless},
	}
	cores, err := coreStateCases()
	if err != nil {
		return nil, err
	}
	cases = append(cases, cores...)
	for _, value := range tokenValueCases() {
		if holdsOnlySourceKinds(value.value) {
			onNode, onMark := tokenValueTrees(value.key, value.value)
			cases = append(cases, sourceCodecCase{"token value " + value.name + " on a node", onNode}, sourceCodecCase{"token value " + value.name + " on a mark", onMark})
		}
	}
	native, err := nativeShapeCases()
	if err != nil {
		return nil, err
	}
	cases = append(cases, native...)
	equated, err := equatedAttributeTree()
	if err != nil {
		return nil, err
	}
	cases = append(cases, sourceCodecCase{"native attribute values Node equality equates", equated})
	kinds, err := nativeDecoderKindsTree()
	if err != nil {
		return nil, err
	}
	cases = append(cases, sourceCodecCase{"native decoder kinds in an element and a V2 mark", kinds})
	parsed, err := Parse(sourceTestMarkdown)
	if err != nil {
		return nil, fmt.Errorf("parse the markdown: %w", err)
	}
	minted := 0
	withIDs, err := ParseWithBlockIDs(sourceTestMarkdown, func() string { minted++; return fmt.Sprintf("b%d", minted) })
	if err != nil {
		return nil, fmt.Errorf("parse the markdown with block ids: %w", err)
	}
	return append(cases, sourceCodecCase{"parsed markdown minting no ids", parsed}, sourceCodecCase{"parsed markdown with full ids", withIDs}), nil
}

const sourceTestMarkdown = "---\ntitle: Front\n---\n\n# Heading\n\n" +
	"Some *emphasis*, __strong__, `code`, [a link](https://example.com \"title\"), " +
	"![an image](https://example.com/i.png \"t\"), <b>html</b> and a note[^1].\\\nAfter a break.\n\n" +
	"- [ ] open\n- [x] done\n  1. nested\n\n> quoted\n\n```go\nx := 1\n```\n\n" +
	"| a | b |\n|:--|--:|\n| 1 | 2 |\n\n" +
	":::ask{#decision urgency=\"high\" multiple=\"false\" state=\"open\"}\nWhich?\n:::\n\n[^1]: The note.\n"

// sourceTestValues holds a value of each kind a source keeps, nil and empty containers apart,
// with the integers past float64's exact range, the signed zeros, infinities and NaN payloads of
// both float kinds, and the kinds nested in one another.
func sourceTestValues() carriedAttrs {
	every := make([]byte, 256)
	for i := range every {
		every[i] = byte(i)
	}
	negativeZero := math.Copysign(0, -1)
	return carriedAttrs{
		"nil":                   nil,
		"false":                 false,
		"true":                  true,
		"string":                "a\x00b\xffc\U0001F600",
		"empty string":          "",
		"int":                   42,
		"int min":               math.MinInt,
		"int max":               math.MaxInt,
		"int64 2^53":            int64(1 << 53),
		"int64 2^53+1":          int64(1<<53 + 1),
		"int64 -1":              int64(-1),
		"int64 min":             int64(math.MinInt64),
		"int64 max":             int64(math.MaxInt64),
		"bigint 2^53+1":         encoding.BigInt(1<<53 + 1),
		"bigint min":            encoding.BigInt(math.MinInt64),
		"float32":               float32(0.1),
		"float32 -0":            math.Float32frombits(0x80000000),
		"float32 +Inf":          float32(math.Inf(1)),
		"float32 -Inf":          float32(math.Inf(-1)),
		"float32 signaling NaN": math.Float32frombits(0x7f800001),
		"float32 NaN payload":   math.Float32frombits(0xffc00123),
		"float64":               0.1,
		"float64 -0":            negativeZero,
		"float64 +Inf":          math.Inf(1),
		"float64 -Inf":          math.Inf(-1),
		"float64 signaling NaN": math.Float64frombits(0x7ff0000000000001),
		"float64 NaN payload":   math.Float64frombits(0xfff8000000000abc),
		"float64 subnormal":     5e-324,
		"bytes":                 every,
		"bytes empty":           []byte{},
		"bytes nil":             []byte(nil),
		"list":                  []any{nil, "x", int64(1), []any{}, map[string]any{}},
		"list empty":            []any{},
		"list nil":              []any(nil),
		"strings":               []string{"", "a", "\xff"},
		"strings empty":         []string{},
		"strings nil":           []string(nil),
		"floats":                []float64{negativeZero, math.Float64frombits(0x7ff0000000000001), math.Inf(1)},
		"floats empty":          []float64{},
		"floats nil":            []float64(nil),
		"map":                   map[string]any{"": "empty key", "\x00": int64(0), "\xff": []byte{1}},
		"map empty":             map[string]any{},
		"map nil":               map[string]any(nil),
		"attributes":            crdt.Attributes{"strong": map[string]any{}},
		"attributes empty":      crdt.Attributes{},
		"attributes nil":        crdt.Attributes(nil),
		"block values":          BlockValues{"refs": []string{"b1"}},
		"block values empty":    BlockValues{},
		"block values nil":      BlockValues(nil),
		"nested": []any{map[string]any{"attributes": crdt.Attributes{"values": BlockValues{
			"list": []any{encoding.BigInt(-5), float32(2.5), []byte{0}, []float64(nil), crdt.Attributes(nil)},
		}}}},
	}
}

// coreStateCases is a tree for each pattern of field states, each tree holding every node type
// and every mark type with core fields, holding the core struct its codec reads; and one tree of
// those types holding no core struct.
func coreStateCases() ([]sourceCodecCase, error) {
	patterns := []struct {
		name  string
		state func(int) attrState
	}{
		{"held", func(int) attrState { return attrHeld }},
		{"null", func(int) attrState { return attrNull }},
		{"absent", func(int) attrState { return attrAbsent }},
		{"mixed", func(i int) attrState { return []attrState{attrHeld, attrNull, attrAbsent}[i%3] }},
	}
	var cases []sourceCodecCase
	for _, pattern := range patterns {
		tree := &Node{Type: "doc"}
		for _, name := range slices.Sorted(maps.Keys(nodeAttrCodecs)) {
			c := nodeAttrCodecs[name]
			raw, err := coreRaw(name, c.decls, pattern.state, func(field string, value any) bool {
				_, carried := c.decode(map[string]any{field: value}, false, true, true)
				return carried == nil
			})
			if err != nil {
				return nil, err
			}
			core, carried := c.decode(raw, false, true, true)
			if carried != nil {
				return nil, fmt.Errorf("%s: the %s core carries %v", name, pattern.name, carried)
			}
			tree.Children = append(tree.Children, &Node{Type: name, Attrs: Attrs{Core: core}})
		}
		marked := &Node{Type: "text", Text: "marked"}
		for _, name := range slices.Sorted(maps.Keys(markAttrCodecs)) {
			c := markAttrCodecs[name]
			raw, err := coreRaw(name, c.decls, pattern.state, func(field string, value any) bool {
				_, carried := c.decode(map[string]any{field: value}, false, true, false)
				return carried == nil
			})
			if err != nil {
				return nil, err
			}
			core, carried := c.decode(raw, false, true, false)
			if carried != nil {
				return nil, fmt.Errorf("%s: the %s core carries %v", name, pattern.name, carried)
			}
			marked.Marks = append(marked.Marks, Mark{Type: name, Attrs: MarkAttrs{Core: core}})
		}
		tree.Children = append(tree.Children, marked)
		cases = append(cases, sourceCodecCase{"core fields " + pattern.name, tree})
	}
	none := &Node{Type: "doc"}
	for _, name := range slices.Sorted(maps.Keys(nodeAttrCodecs)) {
		none.Children = append(none.Children, &Node{Type: name})
	}
	marked := &Node{Type: "text", Text: "marked"}
	for _, name := range slices.Sorted(maps.Keys(markAttrCodecs)) {
		marked.Marks = append(marked.Marks, Mark{Type: name})
	}
	none.Children = append(none.Children, marked)
	return append(cases, sourceCodecCase{"no core structs", none}), nil
}

// coreRaw is a raw attribute map giving each field of decls the state state(i) names: a nil for
// null, no entry for absent, and for held the first of its candidates that reads (reads) as that
// field rather than being carried.
func coreRaw(typ string, decls []attrDecl, state func(int) attrState, reads func(string, any) bool) (map[string]any, error) {
	raw := make(map[string]any, len(decls))
	for i, decl := range decls {
		switch state(i) {
		case attrNull:
			raw[decl.name] = nil
		case attrHeld:
			candidates := []any{"held " + decl.name, true, 2.0, []any{120.0, 80.5}}
			index := slices.IndexFunc(candidates, func(value any) bool { return reads(decl.name, value) })
			if index < 0 {
				return nil, fmt.Errorf("%s: no candidate value reads as its field %q", typ, decl.name)
			}
			raw[decl.name] = candidates[index]
		}
	}
	return raw, nil
}

// equatedAttributeTree is a document of the blocks whose attribute values
// TestAttributesCompareAsTheBaseCompares holds Node equality to equate, read from Yjs.
func equatedAttributeTree() (*Node, error) {
	negativeZero := math.Copysign(0, -1)
	var blocks []*crdt.YXmlElement
	for _, row := range []struct {
		kind  string
		attrs map[string]any
	}{
		{"table_cell", map[string]any{"colspan": int64(1 << 53)}},
		{"table_cell", map[string]any{"colspan": int64(1<<53 + 1)}},
		{"heading", map[string]any{"level": negativeZero}},
		{"heading", map[string]any{"level": int(0)}},
		{"paragraph", nil},
		{"paragraph", map[string]any{"blockId": nil}},
		{"paragraph", map[string]any{"blockId": ""}},
		{"paragraph", map[string]any{"future": negativeZero}},
		{"paragraph", map[string]any{"future": int(0)}},
		{"paragraph", map[string]any{"future": []byte("a")}},
		{"paragraph", map[string]any{"future": "YQ=="}},
		{"paragraph", map[string]any{"future": int64(5)}},
		{"paragraph", map[string]any{"future": float64(5)}},
		{"paragraph", map[string]any{"future": []any{"a"}}},
		{"paragraph", map[string]any{"future": []string{"a"}}},
		{"paragraph", map[string]any{"future": map[string]any{"n": int64(1)}}},
		{"paragraph", map[string]any{"future": map[string]any{"n": float64(1)}}},
	} {
		blocks = append(blocks, attributeTestBlock(row.kind, row.attrs))
	}
	tree, err := Read(attributeTestFragment(blocks...))
	if err != nil {
		return nil, fmt.Errorf("read the equated attribute values: %w", err)
	}
	return tree, nil
}

// nativeShapeCases is each native list item shape the strict reader refuses, read from Yjs, with
// the item unchecked and checked.
func nativeShapeCases() ([]sourceCodecCase, error) {
	empty := func() any { return sourceElement("paragraph", nil) }
	after := func() any { return sourceElement("paragraph", nil, "After") }
	shapes := []struct {
		name     string
		children func() []any
	}{
		{"a list item holding a multiline HTML-only paragraph", func() []any {
			return []any{sourceElement("paragraph", nil, sourceElement("html", map[string]any{"value": "<span>\nwide\n</span>"}))}
		}},
		{"a raw empty first paragraph alone", func() []any { return []any{empty()} }},
		{"a raw empty first paragraph before code", func() []any {
			return []any{empty(), sourceElement("code_block", map[string]any{"language": "go"}, "x := 1")}
		}},
		{"a raw empty first paragraph before a list", func() []any {
			return []any{empty(), sourceElement("bullet_list", nil, sourceElement("list_item", nil, sourceElement("paragraph", nil, "inner")))}
		}},
		{"two raw empty paragraphs before a paragraph", func() []any { return []any{empty(), empty(), after()} }},
		{"a break-only first paragraph", func() []any {
			return []any{sourceElement("paragraph", nil, sourceElement("hardbreak", nil)), after()}
		}},
	}
	var cases []sourceCodecCase
	for _, shape := range shapes {
		var items []any
		for _, checked := range []bool{false, true} {
			items = append(items, sourceElement("list_item", map[string]any{BlockIDAttr: fmt.Sprintf("item-%t", checked), "checked": checked}, shape.children()...))
		}
		tree, err := Read(attributeTestFragment(sourceElement("bullet_list", map[string]any{BlockIDAttr: "list"}, items...)))
		if err != nil {
			return nil, fmt.Errorf("%s: read the native tree: %w", shape.name, err)
		}
		cases = append(cases, sourceCodecCase{"native " + shape.name, tree})
	}
	return cases, nil
}

// sourceElement is a detached Yjs element named name, holding attrs and, in order, children: each
// an element, or a string as a text.
func sourceElement(name string, attrs map[string]any, children ...any) *crdt.YXmlElement {
	element := crdt.NewYXmlElement(name)
	for key, value := range attrs {
		element.SetAttributeValue(nil, key, value)
	}
	for i, child := range children {
		switch child := child.(type) {
		case *crdt.YXmlElement:
			element.InsertElement(nil, i, child)
		case string:
			text := crdt.NewYXmlText()
			text.Insert(nil, 0, child, nil)
			element.InsertText(nil, i, text)
		}
	}
	return element
}

// nativeDecoderKindsTree is a paragraph whose element attributes and whose strong mark hold a
// BigInt, a []byte and a finite float32, as Read reads them from a peer's V2 update. ygo's text
// writer turns a BigInt mark value into an int64, as a peer's lib0 does not, so the mark's values
// are written as placeholders and the update rewritten to hold each value's own lib0 encoding.
func nativeDecoderKindsTree() (*Node, error) {
	kinds := map[string]any{"big": encoding.BigInt(1<<53 + 1), "bytes": []byte{0, 1, 0xff}, "f32": float32(1.25)}
	placeholder := func(name string) string { return "source-codec-placeholder-" + name }
	mark := map[string]any{"marker": "_"}
	for name := range kinds {
		mark[name] = placeholder(name)
	}
	paragraph := sourceElement("paragraph", map[string]any{BlockIDAttr: "p1", "big": kinds["big"], "bytes": kinds["bytes"], "f32": kinds["f32"]})
	run := crdt.NewYXmlText()
	run.Insert(nil, 0, "native", crdt.Attributes{"strong": mark})
	paragraph.InsertText(nil, 0, run)
	writer := crdt.New(crdt.WithClientID(7))
	frag := writer.GetXmlFragment("prosemirror")
	writer.Transact(func(txn *crdt.Transaction) { frag.InsertElement(txn, 0, paragraph) })
	update := crdt.EncodeStateAsUpdateV2(writer, nil)
	for name, value := range kinds {
		written := encoding.EncodeBytes(func(e *encoding.Encoder) { e.WriteAny(placeholder(name)) })
		if count := bytes.Count(update, written); count != 1 {
			return nil, fmt.Errorf("the V2 update holds the %s placeholder %d times, want once", name, count)
		}
		update = bytes.Replace(update, written, encoding.EncodeBytes(func(e *encoding.Encoder) { e.WriteAny(value) }), 1)
	}
	native := crdt.New(crdt.WithClientID(8))
	if err := crdt.ApplyUpdateV2(native, update, nil); err != nil {
		return nil, fmt.Errorf("apply the rewritten V2 update: %w", err)
	}
	tree, err := Read(native.GetXmlFragment("prosemirror"))
	if err != nil {
		return nil, fmt.Errorf("read the native tree: %w", err)
	}
	element := tree.Children[0].Attrs.carried
	marks := tree.Children[0].Children[0].Marks
	if len(marks) != 1 || marks[0].Type != "strong" {
		return nil, fmt.Errorf("the native text has marks %v, want one strong mark", marks)
	}
	for name, value := range kinds {
		for where, held := range map[string]any{"element": element[name], "mark": marks[0].Attrs.carried[name]} {
			if reflect.TypeOf(held) != reflect.TypeOf(value) {
				return nil, fmt.Errorf("the native %s holds %s as %T, want %T", where, name, held, value)
			}
		}
	}
	return tree, nil
}
