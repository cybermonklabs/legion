package pmdoc

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

func TestSpliceTakesTheAllowedStructuralChanges(t *testing.T) {
	t.Parallel()
	definition := footnoteDefinition("n", paragraph("note"))
	for _, row := range []struct {
		name   string
		doc    *Node
		change func(*Node) blockChange
	}{
		{"leading mark becomes first", &Node{Type: "doc", Children: []*Node{paragraph("intro"), paragraph("\ufeffkept"), paragraph("last")}}, func(doc *Node) blockChange { return newBlockChanger(doc, "deleted", "first deleted").remove().done() }},
		{"leading mark stops being first", &Node{Type: "doc", Children: []*Node{paragraph("\ufeffkept"), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "new first").insert(paragraph("intro")).done()
		}},
		{"first list inserted", &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, paragraph("kept"))), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "new first").insert(bulletList(false, listItem(false, paragraph("intro")))).done()
		}},
		{"first list deleted", &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, paragraph("intro"))), bulletList(false, listItem(false, paragraph("kept"))), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "deleted", "first deleted").remove().done()
		}},
		{"first list changes kind", &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, paragraph("kept"))), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "first changed").replace(&Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: []*Node{listItem(false, paragraph("kept"))}}).done()
		}},
		{"closed first front matter edited", &Node{Type: "doc", Children: []*Node{{Type: "frontmatter", Children: []*Node{{Type: "text", Text: "---\ntitle: old\n---"}}}, paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "first edited").replace(&Node{Type: "frontmatter", Children: []*Node{{Type: "text", Text: "---\ntitle: new\n---"}}}).done()
		}},
		{"definition text changes", &Node{Type: "doc", Children: []*Node{paragraph("intro"), definition, paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "definition changed").keep(1).replace(footnoteDefinition("n", paragraph("longer note"))).done()
		}},
		{"duplicate definition inserted", &Node{Type: "doc", Children: []*Node{paragraph("intro"), definition, paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "duplicate inserted").keep(2).insert(footnoteDefinition("n", paragraph("another note"))).done()
		}},
		{"duplicate definition deleted", &Node{Type: "doc", Children: []*Node{paragraph("intro"), definition, footnoteDefinition("n", paragraph("another note")), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "deleted", "duplicate deleted").keep(2).remove().done()
		}},
		{"marker class changes", &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, paragraph("one"))), paragraph("between"), bulletList(false, listItem(false, paragraph("two")))}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "paragraph emptied").keep(1).replace(paragraph("")).done()
		}},
		{"a list with spanned cells changes its marker", &Node{Type: "doc", Children: []*Node{bulletList(false, listItem(false, paragraph("one"))), bulletList(false, listItem(false, paragraph("two"), spliceTableOverHalfTheSpanBudget())), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "deleted", "first list deleted").remove().done()
		}},
		{"charged table deleted", &Node{Type: "doc", Children: []*Node{paragraph("intro"), spliceSpanTable(), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "deleted", "table deleted").keep(1).remove().done()
		}},
		{"charged table replaced", &Node{Type: "doc", Children: []*Node{paragraph("intro"), spliceSpanTable(), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "changed", "table replaced").keep(1).replace(spliceSpanTable()).done()
		}},
		{"charged table inserted", &Node{Type: "doc", Children: []*Node{paragraph("intro"), paragraph("last")}}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "table inserted").keep(1).insert(spliceSpanTable()).done()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown, offsets, layout, err := RenderWithLayout(row.doc)
			if err != nil {
				t.Fatal(err)
			}
			change := row.change(row.doc)
			if !assertSpliceIsWhole(t, row.name, markdown, offsets, layout, row.doc, change.next, change.runs) {
				t.Fatal("allowed change declined")
			}
		})
	}
}

func TestSpliceTakesClosedFirstFrontMatterInsertionAndDeletion(t *testing.T) {
	t.Parallel()
	front := &Node{Type: "frontmatter", Attrs: Attrs{BlockID: Some("front")}, Children: []*Node{{Type: "text", Text: "---\ntitle: t\n---"}}}
	plain, leading, last := paragraph("second"), paragraph("\ufeffsecond"), paragraph("third")
	plain.Attrs.BlockID, leading.Attrs.BlockID, last.Attrs.BlockID = Some("second"), Some("leading"), Some("third")
	for _, row := range []struct {
		name   string
		blocks []*Node
		change func(*Node) blockChange
	}{
		{"deleted before leading mark", []*Node{front, leading, last}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "deleted", "first deleted").remove().done()
		}},
		{"deleted before plain paragraph", []*Node{front, plain, last}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "deleted", "first deleted").remove().done()
		}},
		{"inserted before leading mark", []*Node{leading, last}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "new first").insert(front).done()
		}},
		{"inserted before plain paragraph", []*Node{plain, last}, func(doc *Node) blockChange {
			return newBlockChanger(doc, "inserted", "new first").insert(front).done()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: row.blocks}
			markdown, offsets, layout, err := RenderWithLayout(doc)
			if err != nil {
				t.Fatal(err)
			}
			change := row.change(doc)
			if !assertSpliceIsWhole(t, row.name, markdown, offsets, layout, doc, change.next, change.runs) {
				t.Fatal("closed first front-matter change declined")
			}
		})
	}
}

func TestSpliceDeclineKeepsTheCallersWholeRender(t *testing.T) {
	t.Parallel()
	doc := &Node{Type: "doc", Children: []*Node{paragraph("intro"), paragraph("last")}}
	empty := &Node{Type: "doc", Children: []*Node{paragraph("")}}
	for _, row := range []struct {
		name, want string
		doc        *Node
		change     blockChange
		refused    bool
	}{
		{"block read refused", "intro\n\nlast edited\n", doc, newBlockChanger(doc, "changed", "last edited").keep(1).replace(paragraph("last edited")).done(), true},
		{"empty rendering gains text", "first\n", empty, newBlockChanger(empty, "changed", "first written").replace(paragraph("first")).done(), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown, offsets, layout, err := RenderWithLayout(row.doc)
			if err != nil {
				t.Fatal(err)
			}
			read := func(index int) (*Node, error) {
				if row.refused {
					return nil, errors.New("block read refused")
				}
				return row.change.next.Children[index], nil
			}
			before, offsetsBefore := cloneLayout(layout), slices.Clone(offsets)
			if _, _, _, ok := layout.Splice(markdown, offsets, row.change.runs, read, nil); ok {
				t.Error("browser splice accepted an unreadable block or unusable layout")
			}
			if !reflect.DeepEqual(layout, before) || !reflect.DeepEqual(offsets, offsetsBefore) {
				t.Fatal("declined splice changed its input layout or offsets")
			}
			valid, err := ValidateDocument(row.change.next, "the caller's whole render")
			if err != nil {
				t.Fatal(err)
			}
			got, positions, held, err := valid.RenderWithLayout()
			if err != nil {
				t.Fatal(err)
			}
			if got != row.want {
				t.Errorf("caller rendered %q, want %q", got, row.want)
			}
			want, wantOffsets, wantLayout, err := RenderWithLayout(row.change.next)
			if err != nil || got != want || !reflect.DeepEqual(positions, wantOffsets) || !reflect.DeepEqual(held, wantLayout) {
				t.Fatalf("caller's fallback differs from the whole render: %v", err)
			}
		})
	}
}

func TestSpliceOfGeneratedNestedLiteralsEqualsTheWholeRender(t *testing.T) {
	t.Parallel()
	const seed, documents = uint64(743003), 256
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	probes := literalProbes()
	tally := newSpliceTally()
	for generated := range documents {
		probe := probes[rng.IntN(len(probes))]
		switch rng.IntN(5) {
		case 0:
			probe = &Node{Type: "blockquote", Children: []*Node{probe}}
		case 1:
			probe = bulletList(false, listItem(false, paragraph("item"), probe))
		case 2:
			probe = footnoteDefinition("n", probe)
		case 3:
			probe = &Node{Type: "callout", Attrs: Attrs{BlockID: Some(fmt.Sprintf("generated-%d", generated)), Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{probe}}
		}
		doc := &Node{Type: "doc", Children: []*Node{paragraph("intro"), probe, paragraph("follower")}}
		if rng.IntN(2) == 0 {
			doc.Children = append(doc.Children, footnoteDefinition("n", paragraph("note")))
		}
		markdown, offsets, layout, err := RenderWithLayout(doc)
		if err != nil {
			t.Fatalf("generated %d: render: %v", generated, err)
		}
		tally.countDocument()
		for index, block := range doc.Children {
			changed := edited(block)
			if changed == nil {
				continue
			}
			name := fmt.Sprintf("generated %d block %d", generated, index)
			ok := assertSpliceIsWhole(t, name, markdown, offsets, layout, doc, replaceBlocks(doc, map[int]*Node{index: changed}), changedRuns(len(doc.Children), []int{index}))
			tally.count("changed", false, ok)
			if !ok {
				t.Errorf("%s: Splice declined", name)
			}
		}
	}
	tally.log(t, fmt.Sprintf("generated nested literals, seed %d", seed))
}

func literalProbes() []*Node {
	inline := func(node *Node) *Node {
		return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Before "}, node, {Type: "text", Text: " after."}}}
	}
	html := func(value string) *Node {
		return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
	}
	code := func(value string) *Node {
		return inline(&Node{Type: "text", Text: value, Marks: []Mark{{Type: "inlineCode"}}})
	}
	link := func(title string) *Node {
		return inline(&Node{Type: "text", Text: "link", Marks: []Mark{{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some("https://example.com"), Title: Some(title)}}}}})
	}
	fence := func(language string) *Node {
		return &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Some(language)}}, Children: []*Node{{Type: "text", Text: "x := 1"}}}
	}
	return []*Node{
		inline(html("<span>")),
		inline(html("</span>")),
		inline(html("<br/>")),
		inline(html("<!-- c -->")),
		inline(html("<span title=\"a\nb\">")),
		code("a\nb"),
		link("a\nb"),
		link("~note"),
		fence("~x"),
		fence("`\n~~~"),
		inline(html("<!--")),
		inline(html("<span\n\ntitle>")),
		inline(html("word")),
		inline(html("~~~")),
		{Type: "paragraph", Children: []*Node{html("<span>")}},
		fence("~`"),
		code("a\n~~~\nb"),
		code("a\n- one"),
		code("a\n\nb"),
		link("a\n~~~\nb"),
	}
}

func spliceCell(kind, value string, columns, rows float64) *Node {
	return &Node{Type: kind, Attrs: Attrs{Core: TableCellAttrs{Alignment: Null[string](), Colspan: Some(columns), Colwidth: Null[[]float64](), Rowspan: Some(rows)}}, Children: []*Node{paragraph(value)}}
}

func spliceSpanTable() *Node {
	return &Node{Type: "table", Children: []*Node{
		{Type: "table_header_row", Children: []*Node{spliceCell("table_header", "a", 1, 1), spliceCell("table_header", "b", 1, 1)}},
		{Type: "table_row", Children: []*Node{spliceCell("table_cell", "c", 2, 1)}},
	}}
}

func TestSpliceReclassifiesTheVerbatimPredecessor(t *testing.T) {
	t.Parallel()
	caller := &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "A call of [x] beside "}, spliceHTML("<span>"), {Type: "text", Text: " after."}}}
	plain := paragraph("last")
	definition := &Node{Type: "frontmatter", Children: []*Node{{Type: "text", Text: "---\n[x]: https://example.com\n---"}}}
	before := &Node{Type: "doc", Children: []*Node{paragraph("intro"), caller, plain}}
	for _, row := range []struct {
		name   string
		doc    *Node
		change blockChange
		marked bool
	}{
		{"replaced follower", before, newBlockChanger(before, "changed", "replace").keep(2).replace(definition).done(), true},
		{"inserted follower", before, newBlockChanger(before, "inserted", "insert").keep(2).insert(definition).done(), true},
	} {
		t.Run(row.name, func(t *testing.T) { assertPredecessorFlag(t, row.doc, row.change, row.marked) })
	}
	withDefinition := &Node{Type: "doc", Children: []*Node{paragraph("intro"), caller, definition, plain}}
	assertPredecessorFlag(t, withDefinition, newBlockChanger(withDefinition, "deleted", "delete").keep(2).remove().done(), false)
}

func assertPredecessorFlag(t *testing.T, doc *Node, change blockChange, marked bool) {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	got, _, next, ok := layout.Splice(markdown, offsets, change.runs, func(index int) (*Node, error) { return change.next.Children[index], nil }, nil)
	if !ok {
		t.Fatal("room splice declined")
	}
	want, _, whole, err := RenderWithLayout(change.next)
	if err != nil || got != want || !sameSpliceStructure(next, whole) {
		t.Fatalf("splice differs from whole: %v", err)
	}
	if flagged := next.flags[1]&blockVerbatimText != 0; flagged != marked {
		t.Fatalf("predecessor flagged %t, want %t", flagged, marked)
	}
}

func spliceHTML(value string) *Node {
	return &Node{Type: "html", Attrs: Attrs{Core: HTMLAttrs{Value: Some(value)}}}
}

func sameSpliceStructure(a, b *Layout) bool {
	return slices.Equal(a.ends, b.ends) && slices.Equal(a.flags, b.flags) && a.spanCells == b.spanCells && a.incremental == b.incremental &&
		reflect.DeepEqual(a.labels, b.labels) && reflect.DeepEqual(a.sources, b.sources) && a.folded == b.folded && slices.Equal(a.marked, b.marked)
}

func spliceTableOverHalfTheSpanBudget() *Node {
	const rows = 60
	table := &Node{Type: "table", Children: []*Node{
		{Type: "table_header_row", Children: []*Node{spliceCell("table_header", "a", 1, 1)}},
		{Type: "table_row", Children: []*Node{spliceCell("table_cell", "b", maxSpanCells*0.6/rows, rows)}},
	}}
	for range rows - 1 {
		table.Children = append(table.Children, &Node{Type: "table_row", Children: []*Node{spliceCell("table_cell", "c", 1, 1)}})
	}
	return table
}
