package pmdoctest

import (
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Tables makes tables, and edits of them, that one seed decides. A test that reads or renders only
// the changed rows of a table compares that with the whole table over them, and names the seed of
// a difference.
type Tables struct {
	random *rand.Rand
	minted int
}

// NewTables makes the tables of seed.
func NewTables(seed uint64) *Tables {
	return &Tables{random: rand.New(rand.NewPCG(seed, 0))}
}

// Table is a table of 1 to 40 rows under a header, each of its blocks with an id of its own. One in
// ten holds a cell that spans, one in ten a row with fewer cells than the header, and one in ten a
// row that reads back as more than one, since a cell of it holds a line end. In one of three, some
// cells are aligned otherwise than their header.
func (t *Tables) Table() *pmdoc.Node {
	width, rows := 1+t.random.IntN(4), 1+t.random.IntN(40)
	header := &pmdoc.Node{Type: "table_header_row", Attrs: t.id()}
	for range width {
		header.Children = append(header.Children, t.cell("table_header", t.alignment()))
	}
	table := &pmdoc.Node{Type: "table", Attrs: t.id(), Children: []*pmdoc.Node{header}}
	for range rows {
		row := t.row(table)
		for column, cell := range row.Children {
			align(cell, alignmentOf(header.Children[column]))
		}
		table.Children = append(table.Children, row)
	}
	if t.random.IntN(3) == 0 {
		for range 1 + t.random.IntN(3) {
			align(t.bodyCell(table), t.alignment())
		}
	}
	switch t.random.IntN(10) {
	case 0:
		t.span(t.bodyCell(table))
	case 1:
		row := t.bodyRow(table)
		row.Children = row.Children[:t.random.IntN(width)]
	case 2:
		write(t.bodyCell(table), t.split())
	}
	return table
}

// Merge joins one to three pairs of cells that stand side by side or one under the other, as an
// editor does: the first cell spans both places, and the other one goes. So the row of the other is
// shorter than the table, and where the header loses a cell each other row is longer than it.
func (t *Tables) Merge(table *pmdoc.Node) {
	for range 1 + t.random.IntN(3) {
		at := t.random.IntN(len(table.Children))
		row := table.Children[at]
		if len(row.Children) == 0 {
			continue
		}
		column, across := t.random.IntN(len(row.Children)), t.random.IntN(2) == 0
		cell := row.Children[column]
		attrs, _ := cell.Attrs.Core.(pmdoc.TableCellAttrs)
		other, place := row, column+1
		if !across {
			if at == 0 || at+1 == len(table.Children) {
				continue
			}
			other, place = table.Children[at+1], column
		}
		if place >= len(other.Children) || len(other.Children) == 1 {
			continue
		}
		if across {
			attrs.Colspan = pmdoc.Some(attrs.Colspan.Or(1) + 1)
		} else {
			attrs.Rowspan = pmdoc.Some(attrs.Rowspan.Or(1) + 1)
		}
		cell.Attrs.Core = attrs
		other.Children = slices.Delete(other.Children, place, place+1)
	}
}

func (t *Tables) row(table *pmdoc.Node) *pmdoc.Node {
	row := &pmdoc.Node{Type: "table_row", Attrs: t.id()}
	for range table.Children[0].Children {
		row.Children = append(row.Children, t.cell("table_cell", pmdoc.Null[string]()))
	}
	return row
}

// Edit is a copy of table after one edit, and the name of that edit: some cells have other content,
// alignment or spans, rows are added or deleted, a row is replaced by one of the same words with
// other ids, mostly beside a changed cell, or the header changes. The cells of an added row are not
// aligned yet, as in an edit that has not settled them.
func (t *Tables) Edit(table *pmdoc.Node) (edited *pmdoc.Node, edit string) {
	edited = copied(table)
	at := 1 + t.random.IntN(len(edited.Children)-1)
	switch choice := t.random.IntN(12); {
	case choice < 5:
		for range 1 + t.random.IntN(3) {
			if cell := t.bodyCell(edited); cell != nil {
				if t.random.IntN(10) == 0 {
					write(cell, t.split())
				} else {
					write(cell, t.content()...)
				}
				if t.random.IntN(4) == 0 {
					align(cell, t.alignment())
				}
			}
		}
		return edited, "cells changed"
	case choice < 7:
		for range 1 + t.random.IntN(2) {
			edited.Children = slices.Insert(edited.Children, at, t.row(edited))
		}
		return edited, "rows added"
	case choice < 9 && len(edited.Children) > 2:
		edited.Children = slices.Delete(edited.Children, at, at+1)
		return edited, "a row deleted"
	case choice < 10:
		pmdoc.Walk(edited.Children[at], func(node *pmdoc.Node) bool {
			if node.ID() != "" {
				node.Attrs.BlockID = t.id().BlockID
			}
			return true
		})
		if cell := t.bodyCell(edited); cell != nil && t.random.IntN(4) > 0 {
			write(cell, t.content()...)
		}
		return edited, "a row replaced by the same words"
	case choice < 11:
		if cell := t.bodyCell(edited); cell != nil {
			t.span(cell)
		}
		return edited, "a cell spans"
	default:
		cells := edited.Children[0].Children
		cell := cells[t.random.IntN(len(cells))]
		if t.random.IntN(2) == 0 {
			align(cell, t.alignment())
		} else {
			write(cell, t.content()...)
		}
		return edited, "the header changed"
	}
}

func (t *Tables) id() pmdoc.Attrs {
	t.minted++
	return pmdoc.Attrs{BlockID: pmdoc.Some(fmt.Sprintf("table-part-%d", t.minted))}
}

func (t *Tables) cell(kind string, alignment pmdoc.Attr[string]) *pmdoc.Node {
	cell := &pmdoc.Node{Type: kind, Attrs: t.id(), Children: []*pmdoc.Node{{Type: "paragraph", Attrs: t.id()}}}
	cell.Attrs.Core = pmdoc.TableCellAttrs{
		Alignment: alignment, Colspan: pmdoc.Some(1.0), Colwidth: pmdoc.Null[[]float64](), Rowspan: pmdoc.Some(1.0),
	}
	write(cell, t.content()...)
	return cell
}

func (t *Tables) alignment() pmdoc.Attr[string] {
	return []pmdoc.Attr[string]{pmdoc.Null[string](), pmdoc.Some("left"), pmdoc.Some("center"), pmdoc.Some("right")}[t.random.IntN(4)]
}

func (t *Tables) bodyRow(table *pmdoc.Node) *pmdoc.Node {
	return table.Children[1+t.random.IntN(len(table.Children)-1)]
}

func (t *Tables) bodyCell(table *pmdoc.Node) *pmdoc.Node {
	row := t.bodyRow(table)
	if len(row.Children) == 0 {
		return nil
	}
	return row.Children[t.random.IntN(len(row.Children))]
}

func (t *Tables) span(cell *pmdoc.Node) {
	attrs, _ := cell.Attrs.Core.(pmdoc.TableCellAttrs)
	if t.random.IntN(2) == 0 {
		attrs.Colspan = pmdoc.Some(float64(2 + t.random.IntN(2)))
	} else {
		attrs.Rowspan = pmdoc.Some(float64(2 + t.random.IntN(2)))
	}
	cell.Attrs.Core = attrs
}

func (t *Tables) content() []*pmdoc.Node {
	var content []*pmdoc.Node
	for range t.random.IntN(4) {
		content = append(content, t.inline())
	}
	return content
}

func (t *Tables) inline() *pmdoc.Node {
	text := func(text string, marks ...pmdoc.Mark) *pmdoc.Node {
		return &pmdoc.Node{Type: "text", Text: text, Marks: marks}
	}
	code, number := pmdoc.Mark{Type: "inlineCode"}, t.random.IntN(1000)
	title := pmdoc.Null[string]()
	if number%3 == 0 {
		title = pmdoc.Some("two\nlines")
	}
	link := func(href string, title pmdoc.Attr[string]) pmdoc.Mark {
		return pmdoc.Mark{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some(href), Title: title}}}
	}
	switch t.random.IntN(12) {
	case 0:
		return text(fmt.Sprintf("left | right %d", number))
	case 1:
		return text(fmt.Sprintf("a|b%d", number), code)
	case 2:
		return text(fmt.Sprintf(`one\|two%d`, number), code)
	case 3:
		return text(fmt.Sprintf("the page %d", number), link(fmt.Sprintf("https://example.com/%d?a|b", number), title))
	case 4:
		address := fmt.Sprintf("https://example.com/%d", number)
		return text(address, link(address, pmdoc.Null[string]()))
	case 5:
		return &pmdoc.Node{Type: "footnote_reference", Attrs: pmdoc.Attrs{Core: pmdoc.FootnoteAttrs{Label: pmdoc.Some("note")}}}
	case 6:
		return &pmdoc.Node{Type: "hardbreak", Attrs: pmdoc.Attrs{Core: pmdoc.HardbreakAttrs{IsInline: pmdoc.Some(number%2 == 0)}}}
	case 7:
		return html(fmt.Sprintf(`<b title="a|b%d">`, number))
	case 8:
		return &pmdoc.Node{Type: "image", Attrs: pmdoc.Attrs{Core: pmdoc.ImageAttrs{
			Src: pmdoc.Some(fmt.Sprintf("https://example.com/%d.png", number)), Alt: pmdoc.Some("a | picture"), Title: title,
		}}}
	default:
		return text(fmt.Sprintf("words of cell %d, --- *and* [^note] [more] ", number))
	}
}

func (t *Tables) split() *pmdoc.Node {
	splits := LineEnds()
	return splits[t.minted%len(splits)]
}

// LineEnds is one inline node of each kind that a table cell writes on two lines, so that its row
// reads back as two.
func LineEnds() []*pmdoc.Node {
	return []*pmdoc.Node{
		html("<b\ntitle=\"two lines\">"),
		html("<b\rtitle=\"two lines\">"),
		{Type: "text", Text: "two\nlines", Marks: []pmdoc.Mark{{Type: "inlineCode"}}},
	}
}

func html(value string) *pmdoc.Node {
	return &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(value)}}}
}

func write(cell *pmdoc.Node, content ...*pmdoc.Node) {
	cell.Children[0].Children = content
}

func align(cell *pmdoc.Node, alignment pmdoc.Attr[string]) {
	attrs, _ := cell.Attrs.Core.(pmdoc.TableCellAttrs)
	attrs.Alignment = alignment
	cell.Attrs.Core = attrs
}

func alignmentOf(cell *pmdoc.Node) pmdoc.Attr[string] {
	attrs, _ := cell.Attrs.Core.(pmdoc.TableCellAttrs)
	return attrs.Alignment
}

func copied(node *pmdoc.Node) *pmdoc.Node {
	out := *node
	out.Children = make([]*pmdoc.Node, len(node.Children))
	for index, child := range node.Children {
		out.Children[index] = copied(child)
	}
	return &out
}

// EditedTables is two tables before and after an edit of both. Pairs is how many of them a
// settlement may read by their changed rows (pmdoc.TablePairs), and Settled the alignment to which
// it takes the cell of each body row.
type EditedTables struct {
	Name          string
	Before, After [2]*pmdoc.Node
	Settled       []string
	Pairs         int
}

// TablesWithUnclearCellIDs is edits of tables in which an id does not name one cell: two cells share
// it, or a cell has none. Each call makes new nodes, so a test can change them.
func TablesWithUnclearCellIDs() []EditedTables {
	return []EditedTables{
		{
			"a cell id in two tables",
			[2]*pmdoc.Node{
				namedTable("first", namedCell("shared", "one", "center"), namedCell("a", "two", "left")),
				namedTable("second", namedCell("shared", "three", "left"), namedCell("b", "four", "left")),
			},
			[2]*pmdoc.Node{
				namedTable("first", namedCell("shared", "one", "center"), namedCell("a", "two changed", "left")),
				namedTable("second", namedCell("shared", "three", "left"), namedCell("b", "four changed", "left")),
			},
			[]string{"left", "left", "left", "left"},
			0,
		},
		{
			"a cell id in two tables, one of which loses it",
			[2]*pmdoc.Node{
				namedTable("first", namedCell("shared", "one", "center"), namedCell("a", "two", "left")),
				namedTable("second", namedCell("shared", "three", "left"), namedCell("b", "four", "left")),
			},
			[2]*pmdoc.Node{
				namedTable("first", namedCell("shared", "one", "center"), namedCell("a", "two changed", "left")),
				namedTable("second", namedCell("b", "four", "left")),
			},
			[]string{"left", "left", "left"},
			0,
		},
		{
			"a cell without an id",
			[2]*pmdoc.Node{
				namedTable("first", namedCell("", "one", "center"), namedCell("a", "two", "left")),
				namedTable("second", namedCell("b", "three", "left"), namedCell("c", "four", "left")),
			},
			[2]*pmdoc.Node{
				namedTable("first", namedCell("", "one", "center"), namedCell("a", "two changed", "left")),
				namedTable("second", namedCell("b", "three", "left"), namedCell("c", "four changed", "left")),
			},
			[]string{"left", "left", "left", "left"},
			1,
		},
		{
			"a cell id that the edit repeats",
			[2]*pmdoc.Node{
				namedTable("first", namedCell("shared", "one", "center"), namedCell("a", "two", "left")),
				namedTable("second", namedCell("b", "three", "left"), namedCell("c", "four", "left")),
			},
			[2]*pmdoc.Node{
				namedTable("first", namedCell("shared", "one", "center"), namedCell("a", "two changed", "left")),
				namedTable("second", namedCell("b", "three", "left"), namedCell("shared", "one", "center")),
			},
			[]string{"center", "left", "left", "center"},
			0,
		},
	}
}

func namedTable(id string, cells ...*pmdoc.Node) *pmdoc.Node {
	named := func(kind, part string, children ...*pmdoc.Node) *pmdoc.Node {
		return &pmdoc.Node{Type: kind, Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id + part)}, Children: children}
	}
	header := namedCell(id+"-heading", "State", "left")
	header.Type = "table_header"
	table := named("table", "", named("table_header_row", "-header", header))
	for index, cell := range cells {
		table.Children = append(table.Children, named("table_row", fmt.Sprintf("-row-%d", index+1), cell))
	}
	return table
}

func namedCell(id, text, alignment string) *pmdoc.Node {
	cell := &pmdoc.Node{
		Type: "table_cell",
		Attrs: pmdoc.Attrs{Core: pmdoc.TableCellAttrs{
			Alignment: pmdoc.Some(alignment), Colspan: pmdoc.Some(1.0), Colwidth: pmdoc.Null[[]float64](), Rowspan: pmdoc.Some(1.0),
		}},
		Children: []*pmdoc.Node{{
			Type: "paragraph", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("text " + text)}, Children: []*pmdoc.Node{{Type: "text", Text: text}},
		}},
	}
	if id != "" {
		cell.Attrs.BlockID = pmdoc.Some(id)
	}
	return cell
}
