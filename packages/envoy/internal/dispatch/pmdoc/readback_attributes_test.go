package pmdoc

import (
	"math"
	"reflect"
	"testing"
)

func attributeValues(t *testing.T, name string, typ reflect.Type) []reflect.Value {
	t.Helper()
	var values []any
	switch reflect.Zero(typ).Interface().(type) {
	case Attr[string]:
		values = []any{Some("left"), Attr[string]{}, Null[string](), Some(""), Some("middle")}
	case Attr[float64]:
		values = []any{Some(1.0), Attr[float64]{}, Null[float64](), Some(0.0), Some(math.Copysign(0, -1)), Some(math.NaN())}
	case Attr[bool]:
		values = []any{Some(true), Attr[bool]{}, Null[bool](), Some(false)}
	case Attr[[]float64]:
		values = []any{Some([]float64{1, math.NaN()}), Attr[[]float64]{}, Null[[]float64](), Some([]float64(nil)), Some([]float64{}), Some([]float64{1, 2})}
	default:
		t.Fatalf("%s has the type %s, of which this test has no values", name, typ)
	}
	out := make([]reflect.Value, len(values))
	for index, value := range values {
		out[index] = reflect.ValueOf(value)
	}
	return out
}

func coreForms(t *testing.T, nodeType string) []*Node {
	t.Helper()
	empty, _ := nodeAttrCodecs[nodeType].decode(map[string]any{}, false, false, true)
	core := reflect.TypeOf(empty)
	var forms []*Node
	for _, othersHeld := range []bool{false, true} {
		for field := range core.NumField() {
			for _, value := range attributeValues(t, core.Name()+"."+core.Field(field).Name, core.Field(field).Type) {
				attrs := reflect.New(core).Elem()
				for other := range core.NumField() {
					if othersHeld {
						attrs.Field(other).Set(attributeValues(t, core.Field(other).Name, core.Field(other).Type)[0])
					}
				}
				attrs.Field(field).Set(value)
				forms = append(forms, &Node{Type: nodeType, Attrs: Attrs{Core: attrs.Interface().(CoreAttrs)}})
			}
		}
	}
	return forms
}

func TestAttributesThatListAlikeHoldNoDifference(t *testing.T) {
	t.Parallel()
	for _, member := range reflect.VisibleFields(reflect.TypeFor[Attrs]()) {
		switch member.Name {
		case "BlockID", "Core", "Block", "carried":
		default:
			t.Errorf("a node's attributes have the member %s, which the comparison of two lists does not read", member.Name)
		}
	}
	compare := func(want, got *Node) (alike, differs bool) {
		key, wanted, read, differs := listedAttributeDifference(want, got, skip{})
		alike = attributesListAlike(want, got)
		if alike && differs {
			t.Errorf("a %s with %+v and one with %+v list alike, and differ at %s: %v and %v", want.Type, want.Attrs, got.Attrs, key, wanted, read)
		}
		return alike, differs
	}
	for nodeType := range nodeAttrCodecs {
		forms := coreForms(t, nodeType)
		for _, want := range forms {
			for _, got := range append([]*Node{cloneNode(want)}, forms...) {
				if alike, differs := compare(want, got); !alike && !differs && !leavesOutAlignment(want) {
					t.Errorf("a %s with %+v and one with %+v hold no difference, and do not list alike", nodeType, want.Attrs, got.Attrs)
				}
			}
		}
	}
	var mapped []*Node
	for _, value := range []any{nil, "a", "", true, 1.0, float32(1), 1, math.NaN(), []string{"a"}, []any{"a"}, []any{nil}, map[string]any{"k": 1.0}} {
		for _, name := range []string{"kind", "state", "title", "alignment", BlockIDAttr} {
			mapped = append(mapped,
				&Node{Type: "ask", Attrs: Attrs{Block: BlockValues{name: value}}},
				&Node{Type: "callout", Attrs: Attrs{Block: BlockValues{name: value}}},
				&Node{Type: "table_cell", Attrs: Attrs{Core: TableCellAttrs{}, carried: carriedAttrs{name: value}}},
				&Node{Type: "table_cell", Attrs: Attrs{carried: carriedAttrs{name: value}}},
				&Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("p1"), carried: carriedAttrs{name: value}}},
			)
		}
	}
	mapped = append(mapped, &Node{Type: "ask"}, &Node{Type: "callout"}, &Node{Type: "table_cell"}, &Node{Type: "paragraph"}, &Node{Type: "table_cell", Attrs: Attrs{Core: HeadingAttrs{Level: Some(1.0)}}})
	for _, want := range mapped {
		for _, got := range append([]*Node{cloneNode(want)}, mapped...) {
			compare(want, got)
		}
	}
	for _, doc := range corpusMarkdown(t) {
		tree, err := Parse(doc.markdown)
		if err != nil {
			continue
		}
		again, err := Parse(doc.markdown)
		if err != nil {
			t.Fatal(err)
		}
		var walk func(want, got *Node)
		walk = func(want, got *Node) {
			compare(want, got)
			for index := range min(len(want.Children), len(got.Children)) {
				walk(want.Children[index], got.Children[index])
			}
		}
		walk(asWritten(tree), tree)
		walk(asWritten(tree), again)
	}
}
