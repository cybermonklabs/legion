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
		doc.Transact(func(txn *crdt.Transaction) {
			cell.SetAttributeValue(txn, "colwidth", []float64{7, math.NaN()})
		})
		want := readCallerDocument(t, frag).Children[0].Children[1].Children[0]
		if !equalYElementPNode(cell, want, nil) {
			t.Fatal("the cell does not match its own in-memory float64 widths")
		}
	})
	t.Run("malformed-declared-order", func(t *testing.T) {
		_, frag := nonfiniteNumberDoc(t, "order", math.NaN())
		want := readCallerDocument(t, frag).Children[0]
		if !equalYElementPNode(frag.Children()[0].(*crdt.YXmlElement), want, nil) {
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

func TestMarkSortingOrdersEqualMarksByTheirCanonicalAttributes(t *testing.T) {
	t.Parallel()
	zero, negativeZero := valued(0.0), valued(math.Copysign(0, -1))
	bare, null := Mark{Type: "emphasis"}, valued(nil)
	if !sameMark(zero, negativeZero) || !sameMark(bare, null) {
		t.Fatal("sameMark tells the marks apart, so their order tests no equal marks")
	}
	for _, marks := range [][]Mark{
		{negativeZero, valued(-1.0), zero}, {negativeZero, zero, valued(-1.0)}, {valued(-1.0), negativeZero, zero},
		{valued(-1.0), zero, negativeZero}, {zero, negativeZero, valued(-1.0)}, {zero, valued(-1.0), negativeZero},
	} {
		sortMarks(marks)
		got := []string{fmt.Sprint(marks[0].Attrs.carried["x"]), fmt.Sprint(marks[1].Attrs.carried["x"]), fmt.Sprint(marks[2].Attrs.carried["x"])}
		if want := []string{"-0", "-1", "0"}; !slices.Equal(got, want) {
			t.Errorf("sort ordered the values %v, want %v", got, want)
		}
	}
	for _, marks := range [][]Mark{{bare, null}, {null, bare}} {
		sortMarks(marks)
		if len(marks[0].Attrs.carried) != 0 {
			t.Error("sort put the mark with a null attribute first, want it after the mark without attributes")
		}
	}
}

type countedEncoding struct{ encodings int }

func (c *countedEncoding) MarshalJSON() ([]byte, error) {
	c.encodings++
	return []byte("0"), nil
}

func TestMarkSortingEncodesEachTiedMarkAtMostOnce(t *testing.T) {
	t.Parallel()
	const tied = 99
	for _, pieces := range []int{10, 20} {
		counts := make([]countedEncoding, pieces*tied)
		paragraph := &Node{Type: "paragraph"}
		for piece := range pieces {
			marks := make([]Mark, tied)
			for index := range marks {
				marks[index] = Mark{Type: "proofComment", Attrs: MarkAttrs{
					Core:    RecordMarkAttrs{ID: Some("c1"), By: Some(fmt.Sprintf("user:%02d", tied-index))},
					carried: carriedAttrs{"count": &counts[piece*tied+index]},
				}}
			}
			paragraph.Children = append(paragraph.Children, &Node{Type: "text", Text: "a", Marks: marks})
		}
		sortNodeMarks(paragraph)
		for piece, text := range paragraph.Children {
			for index, mark := range text.Marks {
				if got, want := attrsOf[RecordMarkAttrs](mark.Attrs.Core).By.Value(), fmt.Sprintf("user:%02d", index+1); got != want {
					t.Fatalf("mark %d of piece %d is by %s, want %s", index, piece, got, want)
				}
			}
		}
		encodings, most := 0, 0
		for _, count := range counts {
			encodings += count.encodings
			most = max(most, count.encodings)
		}
		if most > 1 {
			t.Errorf("one sort of each of %d pieces under %d tied marks made %d encodings, %d of one mark; want at most one of each mark", pieces, tied, encodings, most)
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
