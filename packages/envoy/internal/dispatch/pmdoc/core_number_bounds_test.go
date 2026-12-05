package pmdoc

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// yjsTreeOf reads the live document of one top-level element that a Yjs peer wrote, with the
// attributes given and one paragraph or text child holding "Title". The server reads every room
// it settles this way, and a peer can write any number into a core attribute.
func yjsTreeOf(t *testing.T, elementType string, attributes map[string]any) (*Node, error) {
	t.Helper()
	doc := crdt.New(crdt.WithClientID(1))
	frag := doc.GetXmlFragment("prosemirror")
	element := crdt.NewYXmlElement(elementType)
	element.SetAttributeValue(nil, BlockIDAttr, "b1")
	for name, value := range attributes {
		element.SetAttributeValue(nil, name, value)
	}
	text := crdt.NewYXmlText()
	text.Insert(nil, 0, "Title", nil)
	if elementType == "heading" {
		element.InsertText(nil, 0, text)
	} else {
		item := crdt.NewYXmlElement("list_item")
		paragraph := crdt.NewYXmlElement("paragraph")
		paragraph.InsertText(nil, 0, text)
		item.InsertElement(nil, 0, paragraph)
		element.InsertElement(nil, 0, item)
	}
	doc.Transact(func(txn *crdt.Transaction) { frag.InsertElement(txn, 0, element) })
	return Read(frag)
}

// A heading's level reaches the renderer as that many "#" characters. The browser editor holds
// a level of 1 to 6, but a Yjs peer can write any number there. A level the editor cannot hold
// must never reach the renderer: there a level of 2^40 makes the render ask for a terabyte and
// the memory limit ends the process, a level of -1 makes every render of the document panic, and
// a level of 7 renders a paragraph of "#" characters in place of the heading.
func TestAHeadingLevelTheEditorCannotHoldNeverReachesTheRenderer(t *testing.T) {
	t.Parallel()
	for _, level := range []any{0, math.Copysign(0, -1), -1, 7, math.MaxInt32, int64(1) << 40, 1e300} {
		t.Run(fmt.Sprint(level), func(t *testing.T) {
			tree, err := yjsTreeOf(t, "heading", map[string]any{"level": level})
			if err != nil {
				return // refused as outside the schema, so never rendered
			}
			if got := HeadingLevel(tree.Children[0]); got < 1 || got > 6 {
				// Rendering it here would write got "#" characters, which for 2^40 ends this process.
				t.Fatalf("a Yjs heading level of %v reaches the renderer as level %d; the editor holds 1 to 6", level, got)
			}
			markdown, err := Render(tree)
			if err != nil {
				t.Fatalf("render a heading whose Yjs level is %v: %v", level, err)
			}
			reread, err := Parse(markdown)
			if err != nil {
				t.Fatalf("parse %q: %v", markdown, err)
			}
			if got := reread.Children[0].Type; got != "heading" {
				t.Errorf("a heading whose Yjs level is %v renders %q, which reads back as a %s", level, markdown, got)
			}
		})
	}
}

// An ordered list's start reaches the markdown as its first marker's number, and CommonMark reads
// a marker only of zero to nine digits. A start a Yjs peer writes that the markdown cannot carry
// (a negative, a number of more than nine digits, NaN, an infinity) must not be rendered as a
// marker: rendered so, the list reads back as a paragraph, and NaN or an infinity renders as
// -9223372036854775808.
func TestAnOrderedListStartTheMarkdownCannotCarryRendersAList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		order any
		want  int
	}{
		{math.Copysign(0, -1), 0},
		{-4, 1},
		{int64(1) << 40, 1},
		{math.NaN(), 1},
		{math.Inf(1), 1},
	} {
		t.Run(fmt.Sprint(row.order), func(t *testing.T) {
			tree, err := yjsTreeOf(t, "ordered_list", map[string]any{"order": row.order})
			if err != nil {
				t.Fatal(err)
			}
			const firstItemText = 3 // One opening token each for the list, item, and paragraph.
			marker, ok := MarkerAt(tree, firstItemText)
			if !ok || marker.Kind != MarkerOrdered {
				t.Fatalf("a Yjs order of %v: first item marker = %+v, found = %t; want an ordered marker", row.order, marker, ok)
			}
			if marker.Number != row.want {
				t.Fatalf("a Yjs order of %v reads as %d, want %d", row.order, marker.Number, row.want)
			}
			markdown, err := Render(tree)
			if err != nil {
				t.Fatalf("render an ordered list whose Yjs order is %v: %v", row.order, err)
			}
			if prefix := fmt.Sprintf("%d. ", row.want); !strings.HasPrefix(markdown, prefix) {
				t.Fatalf("a Yjs order of %v renders %q, want prefix %q", row.order, markdown, prefix)
			}
			reread, err := Parse(markdown)
			if err != nil {
				t.Fatalf("parse %q: %v", markdown, err)
			}
			if got := reread.Children[0].Type; got != "ordered_list" {
				t.Errorf("an ordered list whose Yjs order is %v renders %q, which reads back as a %s", row.order, markdown, got)
			}
		})
	}
}

func TestATableCellWithANonfiniteColspanRendersOneColumn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		span float64
		want int
	}{
		{"positive infinity", math.Inf(1), 1},
		{"negative infinity", math.Inf(-1), 1},
		{"NaN", math.NaN(), 1},
		{"large finite", 1 << 40, maxColspan},
	} {
		t.Run(row.name, func(t *testing.T) {
			doc := crdt.New()
			frag := doc.GetXmlFragment("prosemirror")
			table := crdt.NewYXmlElement("table")
			for i, kind := range []struct{ row, cell string }{
				{"table_header_row", "table_header"},
				{"table_row", "table_cell"},
			} {
				yrow := crdt.NewYXmlElement(kind.row)
				cell := crdt.NewYXmlElement(kind.cell)
				if i == 1 {
					cell.SetAttributeValue(nil, "colspan", row.span)
				}
				paragraph := crdt.NewYXmlElement("paragraph")
				text := crdt.NewYXmlText()
				text.Insert(nil, 0, "cell", nil)
				paragraph.InsertText(nil, 0, text)
				cell.InsertElement(nil, 0, paragraph)
				yrow.InsertElement(nil, 0, cell)
				table.InsertElement(nil, i, yrow)
			}
			doc.Transact(func(txn *crdt.Transaction) { frag.InsertElement(txn, 0, table) })
			tree, err := Read(frag)
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := Render(tree)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSuffix(markdown, "\n"), "\n")
			if got := strings.Count(lines[len(lines)-1], "|") - 1; got != row.want {
				t.Fatalf("a Yjs colspan of %v renders %d columns, want %d", row.span, got, row.want)
			}
		})
	}
}
