package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestAttributeEqualityCallerContracts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		a, b func() any
		want bool
	}{
		{"float32-in-carried-object", func() any { return map[string]any{"n": float32(math.NaN())} }, nil, true},
		{"float64-slice-in-carried-object", func() any { return map[string]any{"list": []float64{7, math.NaN()}} }, nil, true},
		{"any-slice-in-carried-object", func() any { return map[string]any{"list": []any{7, math.NaN()}} }, nil, true},
		{"nil-and-empty-carried-objects", func() any { return map[string]any(nil) }, func() any { return map[string]any{} }, false},
		{"named-carried-object", func() any { return crdt.Attributes{"n": math.NaN()} }, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			right := row.b
			if right == nil {
				right = row.a
			}
			a, _ := tokenValueTrees("future", row.a())
			b, _ := tokenValueTrees("future", right())
			if got := a.Equal(b); got != row.want {
				t.Fatalf("Equal on the carried objects = %t, want %t", got, row.want)
			}
		})
	}
	t.Run("signed-zero-list-order", func(t *testing.T) {
		_, a := nonfiniteNumberDoc(t, "order", math.Copysign(0, -1))
		_, b := nonfiniteNumberDoc(t, "order", 0)
		if !readCallerDocument(t, a).Equal(readCallerDocument(t, b)) {
			t.Fatal("ordered lists with -0 and 0 compare differently")
		}
	})
	t.Run("malformed-typed-block-value", func(t *testing.T) {
		a, err := Parse(":::ask{#a urgency=\"med\"}\nQuestion?\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		b := cloneNode(a)
		// These malformed values can be compared before validation refuses them.
		a.Children[0].Attrs.Block["urgency"] = []any{math.NaN()}
		b.Children[0].Attrs.Block["urgency"] = []any{math.NaN()}
		if !a.Equal(b) {
			t.Fatal("matching malformed typed-block values compare differently")
		}
	})
	t.Run("nonfinite-mark-attribute", func(t *testing.T) {
		_, a := tokenValueTrees("future", math.NaN())
		_, b := tokenValueTrees("future", math.NaN())
		if !a.Equal(b) {
			t.Fatal("marks with matching NaN attributes compare differently")
		}
	})
}

func TestYjsAttributeMatchingCallerContracts(t *testing.T) {
	t.Parallel()
	t.Run("raw-float64-widths", func(t *testing.T) {
		doc, frag := nonfiniteNumberDoc(t, "colspan", 1)
		cell := callerTableCell(frag)
		// ygo's local SetAttributeValue holds this Go slice as-is. The wire cannot encode it.
		doc.Transact(func(txn *crdt.Transaction) {
			cell.SetAttributeValue(txn, "colwidth", []float64{7, math.NaN()})
		})
		want := readCallerDocument(t, frag).Children[0].Children[1].Children[0]
		if !equalYElementPNode(cell, want) {
			t.Fatal("the cell does not match its own in-memory float64 widths")
		}
	})
	t.Run("malformed-declared-order", func(t *testing.T) {
		_, frag := nonfiniteNumberDoc(t, "order", math.NaN())
		want := readCallerDocument(t, frag).Children[0]
		if !equalYElementPNode(frag.Children()[0].(*crdt.YXmlElement), want) {
			t.Fatal("the ordered list does not match its own carried NaN order")
		}
	})
	t.Run("split-nan-text-runs", func(t *testing.T) {
		_, frag, text := callerMarkedText("strong", true)
		runs := readCallerDocument(t, frag).Children[0].Children
		if len(runs) != 2 {
			t.Fatalf("Read returned %d runs, want two", len(runs))
		}
		if !equalYTextPText(text, runs) {
			t.Fatal("the text matcher did not keep the NaN run boundary that Read returned")
		}
	})
	t.Run("mark-without-codec", func(t *testing.T) {
		doc, frag, _ := callerMarkedText("inlineCode", false)
		want := readCallerDocument(t, frag)
		before := crdt.EncodeStateAsUpdateV1(doc, nil)
		writeUpdate(t, doc, frag, want)
		if !bytes.Equal(before, crdt.EncodeStateAsUpdateV1(doc, nil)) {
			t.Fatal("Update rewrote an unchanged inlineCode mark with a NaN attribute")
		}
	})
}

func TestYjsAttributeRewriteCallerContracts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, key string
		value     any
	}{
		{"any-widths", "colwidth", []any{7, math.NaN()}},
		{"float64-widths", "colwidth", []float64{7, math.NaN()}},
		{"carried-number", "future", math.NaN()},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc, frag := nonfiniteNumberDoc(t, "colspan", 1)
			cell := callerTableCell(frag)
			doc.Transact(func(txn *crdt.Transaction) {
				cell.SetAttributeValue(txn, "alignment", "none")
				cell.SetAttributeValue(txn, row.key, row.value)
			})
			want := readCallerDocument(t, frag)
			// Change the cell's contents so Update must visit it even though its attributes match.
			want.Children[0].Children[1].Children[0].Children[0].Children[0].Text = "changed"
			var keys []string
			stop := cell.Observe(func(event crdt.YXmlEvent) {
				keys = append(keys, slices.Sorted(maps.Keys(event.KeysChanged))...)
			})
			defer stop()
			writeUpdate(t, doc, frag, want)
			if len(keys) != 0 {
				t.Fatalf("editing just the cell text rewrote attributes %v", keys)
			}
			if got := readCallerDocument(t, frag).Children[0].Children[1].Children[0].Children[0].Children[0].Text; got != "changed" {
				t.Fatalf("cell text = %q, want changed", got)
			}
		})
	}
	for _, row := range []struct {
		name, markdown, attribute string
		null, table               bool
		want                      any
	}{
		{"middle-code-missing-language", "Before.\n\n```\ncode\n```\n\nAfter.\n", "language", false, false, ""},
		{"middle-code-null-language", "Before.\n\n```\ncode\n```\n\nAfter.\n", "language", true, false, ""},
		{"middle-cell-missing-alignment", "Before.\n\n| a | b | c |\n| --- | --- | --- |\n| d | e | f |\n\nAfter.\n", "alignment", false, true, "none"},
		{"middle-cell-null-alignment", "Before.\n\n| a | b | c |\n| --- | --- | --- |\n| d | e | f |\n\nAfter.\n", "alignment", true, true, "none"},
		{"middle-paragraph-null-attribute", "Before.\n\nMiddle.\n\nAfter.\n", "future", true, false, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := Parse(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			doc := crdt.New(crdt.WithClientID(1))
			frag := doc.GetXmlFragment("prosemirror")
			writeUpdate(t, doc, frag, tree)
			middle := frag.Children()[1].(*crdt.YXmlElement)
			if row.table {
				middle = middle.Children()[1].(*crdt.YXmlElement).Children()[1].(*crdt.YXmlElement)
			}
			doc.Transact(func(txn *crdt.Transaction) {
				if row.null {
					middle.SetAttributeValue(txn, row.attribute, nil)
				} else {
					middle.DeleteAttribute(txn, row.attribute)
				}
			})
			want := readCallerDocument(t, frag)
			want.Children[0].Children[0].Text = "Before, edited."
			want.Children[2].Children[0].Text = "After, edited."
			if row.table {
				cells := want.Children[1].Children[1].Children
				cells[0].Children[0].Children[0].Text = "d, edited"
				cells[2].Children[0].Children[0].Text = "f, edited"
			}
			writeUpdate(t, doc, frag, want)
			value, held := middle.GetAttributeValue(row.attribute)
			if held != (row.want != nil) || value != row.want {
				t.Fatalf("the middle block holds %s = %#v (held %t), want %#v (held %t)",
					row.attribute, value, held, row.want, row.want != nil)
			}
		})
	}
}

func TestAttributeJSONCallerContracts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		encode   func(*Node) ([]byte, error)
		onMark   bool
		original any
	}{
		{"display-mark", func(n *Node) ([]byte, error) { return json.Marshal(n.toDisplayJSON()) }, true, map[string]any{"number": math.NaN(), "kept": 7}},
		{"full-mark", (*Node).JSON, true, map[string]any{"number": math.NaN(), "kept": 7}},
		{"nested-block-values", (*Node).JSON, false, BlockValues{"number": math.NaN(), "kept": 7}},
	} {
		t.Run(row.name, func(t *testing.T) {
			node, marked := tokenValueTrees("future", row.original)
			if row.onMark {
				node = marked
			}
			got, err := row.encode(node)
			if err != nil {
				t.Fatalf("nonfinite attribute did not encode as null: %v", err)
			}
			if !bytes.Contains(got, []byte(`"future":{"kept":7,"number":null}`)) {
				t.Fatalf("encoding lost the kept field or did not write the nonfinite field as null: %s", got)
			}
			switch original := row.original.(type) {
			case map[string]any:
				assertCallerNaN(t, original["number"])
			case BlockValues:
				assertCallerNaN(t, original["number"])
			}
		})
	}
}

func TestMarkSortingUsesCanonicalAttributesWhenIDsTie(t *testing.T) {
	t.Parallel()
	low := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}, carried: carriedAttrs{"rank": 7.0}}}
	high := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}, carried: carriedAttrs{"rank": math.NaN()}}}
	for _, marks := range [][]Mark{{low, high}, {high, low}} {
		sortMarks(marks)
		if got := marks[0].Attrs.carried["rank"]; got != 7.0 {
			t.Fatalf("sort put rank %v first: want numeric 7 before JSON null", got)
		}
	}
}

func TestWaitingTypeRefusalListsRequiredAndReadableChoices(t *testing.T) {
	t.Parallel()
	var store BlockSchema
	if err := json.Unmarshal(blockSchemaJSON, &store); err != nil {
		t.Fatal(err)
	}
	store.Version++
	for i := range store.Types {
		if store.Types[i].Name != "ask" {
			continue
		}
		for j := range store.Types[i].Attributes {
			state := &store.Types[i].Attributes[j]
			if state.Name == "state" {
				state.Choices = []string{"open", "answered", "archived"}
				state.ChoiceVersions = map[string]BlockElementVersions{"archived": {Since: store.Version}}
			}
		}
	}
	raw, err := json.Marshal(store)
	if err != nil {
		t.Fatal(err)
	}
	_, err = compileManifest(raw)
	want := fmt.Sprintf(`invalid: waiting type "ask" attribute "state" must have choices ["open" "answered" "resolved"] as of version %d, got ["open" "answered"]`, store.Version)
	if err == nil || err.Error() != want {
		t.Fatalf("compileManifest = %v, want %s", err, want)
	}
}

func readCallerDocument(t *testing.T, frag *crdt.YXmlFragment) *Node {
	t.Helper()
	n, err := Read(frag)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func callerTableCell(frag *crdt.YXmlFragment) *crdt.YXmlElement {
	return frag.Children()[0].(*crdt.YXmlElement).Children()[1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlElement)
}

func callerMarkedText(mark string, split bool) (*crdt.Doc, *crdt.YXmlFragment, *crdt.YXmlText) {
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	p := crdt.NewYXmlElement("paragraph")
	text := crdt.NewYXmlText()
	doc.Transact(func(txn *crdt.Transaction) {
		frag.InsertElement(txn, 0, p)
		p.InsertText(txn, 0, text)
		text.Insert(txn, 0, "a", crdt.Attributes{mark: map[string]any{"number": math.NaN()}})
		if split {
			text.Insert(txn, 1, "b", crdt.Attributes{mark: map[string]any{"number": math.NaN()}})
		}
	})
	return doc, frag, text
}

func assertCallerNaN(t *testing.T, value any) {
	t.Helper()
	if n, ok := value.(float64); !ok || !math.IsNaN(n) {
		t.Fatalf("encoding mutated the tree value: got %v, want NaN", value)
	}
}
