package doctext_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const otherWriter = 7

type asked struct {
	writes, reads int
	runs          []doctext.Run
	pieces        []doctext.Piece
}

func (a *asked) of(codec doctext.Codec) doctext.Codec {
	return doctexttest.Codec{
		WriterNumber: codec.Writer(),
		WriteFunc: func(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
			a.writes, a.runs = a.writes+1, append(a.runs, runs...)
			return codec.Write(ctx, runs)
		},
		ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
			a.reads, a.pieces = a.reads+1, append(a.pieces, pieces...)
			return codec.Read(ctx, pieces)
		},
	}
}

func (a *asked) bytesRead() int {
	bytes := 0
	for _, piece := range a.pieces {
		bytes += len(piece.Markdown)
	}
	return bytes
}

func stored(t *testing.T, codec doctext.Codec, markdown string) *pmdoc.RenderedDocument {
	t.Helper()
	read := readOne(t, codec, doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole})
	if read.Refused != nil {
		t.Fatalf("read %q: %v", markdown, read.Refused)
	}
	pmdoc.EnsureBlockIDsWith(documentOf(read.Blocks), counter())
	ids := map[string]string{}
	pathsOf(read.Blocks, "", ids)
	var offsets []pmdoc.BlockOffset
	for _, block := range read.Source {
		if id := ids[block.Path]; id != "" && block.From >= 0 {
			offsets = append(offsets, pmdoc.BlockOffset{ID: id, Type: block.Type, From: block.From, To: block.To})
		}
	}
	document, ok := pmdoc.LayoutOf(pmdoc.ServedSchema(), markdown, read.Blocks, read.Starts, offsets, pmdoc.TextCounts(read.Counts))
	if !ok {
		t.Fatalf("no layout of %q: its blocks start at %v", markdown, read.Starts)
	}
	return document
}

func newBlocks(t *testing.T, markdown string, footnotes ...string) []*pmdoc.Node {
	t.Helper()
	read := readOne(t, doctext.Go(), doctext.Piece{Markdown: markdown, Source: doctext.Sent, Place: doctext.Inside, Footnotes: footnotes})
	if read.Refused != nil {
		t.Fatalf("read %q: %v", markdown, read.Refused)
	}
	pmdoc.EnsureBlockIDs(documentOf(read.Blocks))
	return read.Blocks
}

func spliced(t *testing.T, codec doctext.Codec, before *pmdoc.RenderedDocument, changes ...doctext.Change) *pmdoc.RenderedDocument {
	t.Helper()
	after, err := doctext.Splice(t.Context(), codec, before, changes)
	if err != nil {
		t.Fatalf("splice %+v: %v", changes, err)
	}
	return after
}

func assertStands(t *testing.T, name string, codec doctext.Codec, after *pmdoc.RenderedDocument) {
	t.Helper()
	fresh := stored(t, codec, after.Markdown)
	if !after.Tree.Equal(fresh.Tree) {
		t.Errorf("%s: the text reads as %s, want %s:\n%s", name, typesOf(fresh.Tree.Children), typesOf(after.Tree.Children), after.Markdown)
		return
	}
	if got, want := after.Layout.Reading(), fresh.Layout.Reading(); got != want {
		t.Errorf("%s: the reading is %+v, want %+v:\n%s", name, got, want, after.Markdown)
	}
	placed := func(document *pmdoc.RenderedDocument) string {
		blocks := document.Layout.Blocks()
		for index := range blocks {
			blocks[index].ByEditor = nil
		}
		return fmt.Sprint(blocks)
	}
	if got, want := placed(after), placed(fresh); got != want {
		t.Errorf("%s: the blocks are laid out as\n%s, want\n%s", name, got, want)
	}
	if got, want := writtenPlacesOf(after.Offsets), writtenPlacesOf(fresh.Offsets); !slices.Equal(got, want) {
		t.Errorf("%s: the blocks stand at\n%q, want\n%q, in\n%s", name, got, want, after.Markdown)
	}
}

func writtenPlacesOf(offsets []pmdoc.BlockOffset) []string {
	var places []string
	table := 0
	for _, offset := range offsets {
		if offset.Type == "list_item" || offset.From < table {
			continue
		}
		if offset.Type == "table" {
			table = offset.To
		}
		places = append(places, fmt.Sprintf("%s %d-%d", offset.Type, offset.From, offset.To))
	}
	return places
}

func withChild(block *pmdoc.Node, at, until int, children ...*pmdoc.Node) *pmdoc.Node {
	changed := *block
	changed.Children = slices.Concat(block.Children[:at], children, block.Children[until:])
	return &changed
}

func unitRange(t *testing.T, document *pmdoc.RenderedDocument, block int, units ...int) *doctext.Within {
	t.Helper()
	from, _, ok := document.UnitRange(pmdoc.UnitPlace{Block: block, Inside: units[:1]})
	_, to, both := document.UnitRange(pmdoc.UnitPlace{Block: block, Inside: units[len(units)-1:]})
	if !ok || !both {
		t.Fatalf("no place for the units %v of block %d", units, block)
	}
	return &doctext.Within{From: from, To: to}
}

func wholeText(t *testing.T, blocks []*pmdoc.Node) string {
	t.Helper()
	return writeOne(t, doctext.Go(), doctext.Run{Blocks: blocks, Place: doctext.Whole}).Markdown
}

func tableOf(rows int) string {
	var table strings.Builder
	table.WriteString("| Name | Value |\n| --- | --- |\n")
	for row := range rows {
		fmt.Fprintf(&table, "| row %d | %d |\n", row, row)
	}
	return table.String()
}

func calloutOf(children int) string {
	var callout strings.Builder
	callout.WriteString(":::callout{#c kind=\"note\" title=\"\"}\n")
	for child := range children {
		fmt.Fprintf(&callout, "Words %d\n\n", child)
	}
	return strings.TrimSuffix(callout.String(), "\n") + ":::\n"
}

func TestSpliceAsksForTheChangedPartsOnly(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, markdown, new string
		unit, blocks        int
	}{
		{"a row of a table", "Before\n\n" + tableOf(1000) + "\nAfter\n", "| Name | Value |\n| --- | --- |\n| changed | much longer than before |\n", 500, 2},
		{"a child of a typed block", "Before\n\n" + calloutOf(300) + "\nAfter\n", "Changed, and **longer** than before\n", 100, 1},
	} {
		var calls asked
		codec := calls.of(doctexttest.Renumbered(otherWriter))
		before := stored(t, doctext.Go(), row.markdown)
		child := newBlocks(t, row.new)[0]
		if row.blocks == 2 {
			child = child.Children[1]
		}
		block := withChild(before.Tree.Children[1], row.unit, row.unit+1, child)
		after := spliced(t, codec, before, doctext.Change{From: 1, To: 2, Blocks: []*pmdoc.Node{block}, Inside: unitRange(t, before, 1, row.unit), Units: []int{row.unit}})
		assertStands(t, row.name, doctext.Go(), after)
		if want := wholeText(t, after.Tree.Children); after.Markdown != want {
			t.Errorf("%s: %d bytes, want the %d that the whole document is written as", row.name, len(after.Markdown), len(want))
		}
		given := 0
		for _, run := range calls.runs {
			given += len(run.Blocks)
			if run.Blocks[0].Type == "table" {
				given += len(run.Blocks[0].Children) - 1
			}
		}
		if calls.writes != 1 || calls.reads != 1 || given != row.blocks || calls.bytesRead() > 400 {
			t.Errorf("%s: %d calls write %d blocks or rows, and %d read %d bytes; want one call for %d and one for 400 or fewer", row.name, calls.writes, given, calls.reads, calls.bytesRead(), row.blocks)
		}
	}
	long := strings.Repeat("Some words of a long paragraph. ", 3200)
	before := stored(t, doctext.Go(), "Before\n\n"+long+"end.\n\nAfter\n")
	at := strings.Index(long, "words") + 32*1600
	block := newBlocks(t, long[:at]+"WORDS"+long[at+5:]+"end.\n")[0]
	block.SetID(before.Tree.Children[1].ID())
	after := spliced(t, doctexttest.Failing(doctext.ErrUnavailable), before, doctext.Change{
		From: 1, To: 2, Blocks: []*pmdoc.Node{block}, Inside: &doctext.Within{From: at, To: at + 5}, Written: &doctext.Writing{Markdown: "WORDS", Same: true},
	})
	assertStands(t, "a finished part of a long paragraph", doctext.Go(), after)
}

func TestSpliceKeepsStoredSpelling(t *testing.T) {
	t.Parallel()
	const first, last = "# Title #\n\n* one\n* two\n\nSee \\[x] and \\# 5.\n\n___\n\n", "\n\n+ a\n+ b\n\n~~~go\nx\n~~~\n\nTitle\n===\n"
	before := stored(t, doctext.Go(), first+"Old words"+last)
	after := spliced(t, doctexttest.Respelled(), before, doctext.Change{From: 4, To: 5, Blocks: newBlocks(t, "New words, see [y]\n")})
	if want := first + "New words, see \\[y]" + last; after.Markdown != want {
		t.Errorf("the text is\n%s\nwant\n%s", after.Markdown, want)
	}
	assertStands(t, "stored spelling", doctext.Go(), after)
}

func TestARuleThatComesFirstOpensNoFrontMatter(t *testing.T) {
	t.Parallel()
	codec := doctexttest.Renumbered(otherWriter)
	before := stored(t, codec, "Words\n\n---\n\nOne\n\nTwo\n\n---\n")
	assertStands(t, "the block before a rule is deleted", codec, spliced(t, codec, before, doctext.Change{From: 0, To: 1}))
	before = stored(t, codec, "---\n\nWords\n")
	assertStands(t, "a second rule at the end", codec, spliced(t, codec, before, doctext.Change{From: 2, To: 2, Blocks: newBlocks(t, "Title\n\n---\n")}))
	after := spliced(t, codec, before, doctext.Change{From: 1, To: 2, Blocks: newBlocks(t, "Other words\n")})
	if want := "---\n\nOther words\n"; after.Markdown != want {
		t.Errorf("a document with one rule is written as %q, want %q", after.Markdown, want)
	}
	before = stored(t, codec, "---\ntitle: a\n---\n\nWords\n\n---\n")
	assertStands(t, "front matter stays", codec, spliced(t, codec, before, doctext.Change{From: 1, To: 2, Blocks: newBlocks(t, "Other words\n")}))
	mark := stored(t, codec, "Words\n\n\ufeffMark\n\nEnd\n")
	after = spliced(t, codec, mark, doctext.Change{From: 0, To: 1})
	assertStands(t, "a paragraph that starts with a byte-order mark comes first", codec, after)
}

func TestAListInARowKeepsItsNeighboursApart(t *testing.T) {
	t.Parallel()
	codec := doctexttest.Renumbered(otherWriter)
	for _, row := range []struct {
		name, markdown string
		change         doctext.Change
		want           string
		runs           int
	}{
		{"the first of three is deleted", "- a\n\n* b\n\n- c\n\nEnd\n", doctext.Change{From: 0, To: 1}, "- b\n\n* c\n\nEnd\n", 1},
		{"the paragraph between two is deleted", "- a\n\nWords\n\n- b\n\n* c\n\nEnd\n", doctext.Change{From: 1, To: 2}, "- a\n\n* b\n\n- c\n\nEnd\n", 1},
		{"a list comes between", "1. a\n\nEnd\n", doctext.Change{From: 1, To: 1, Blocks: newBlocks(t, "1. b\n")}, "1. a\n\n1) b\n\nEnd\n", 1},
		{"a list in the other spelling gets a neighbour", "* a\n\nEnd\n", doctext.Change{From: 1, To: 1, Blocks: newBlocks(t, "- b\n")}, "- a\n\n* b\n\nEnd\n", 1},
		{"two in the other spelling come together", "* a\n\nWords\n\n* b\n", doctext.Change{From: 1, To: 2}, "- a\n\n* b\n", 1},
		{"a list in the other spelling stays", "* a\n\nWords\n", doctext.Change{From: 1, To: 2, Blocks: newBlocks(t, "More\n")}, "* a\n\nMore\n", 1},
		{"a finished list beside one", "- a\n\nEnd\n", doctext.Change{From: 1, To: 1, Blocks: newBlocks(t, "- b\n"), Written: &doctext.Writing{Markdown: "- b\n", Starts: []int{0}, Same: true}}, "- a\n\n* b\n\nEnd\n", 1},
	} {
		if row.change.Written != nil {
			written := writeOne(t, codec, doctext.Run{Blocks: row.change.Blocks, Place: doctext.Inside})
			row.change.Written, row.change.Grew = &written, countsOf(t, "- b\n")
		}
		var calls asked
		after := spliced(t, calls.of(codec), stored(t, codec, row.markdown), row.change)
		if after.Markdown != row.want || len(calls.runs) != row.runs {
			t.Errorf("%s: written as %q in %d runs, want %q in %d", row.name, after.Markdown, len(calls.runs), row.want, row.runs)
		}
		assertStands(t, row.name, codec, after)
	}
	blocks := newBlocks(t, "- a\n\nWords\n\n- b\n")
	before := stored(t, codec, wholeText(t, blocks))
	empty := &pmdoc.Node{Type: "paragraph"}
	empty.SetID("empty")
	if after := spliced(t, codec, before, doctext.Change{From: 1, To: 2, Blocks: []*pmdoc.Node{empty}}); after.Markdown != wholeText(t, after.Tree.Children) {
		t.Errorf("two lists with an empty paragraph between them are written as %q, want %q", after.Markdown, wholeText(t, after.Tree.Children))
	}
}

func countsOf(t *testing.T, markdown string) doctext.Counts {
	t.Helper()
	return readOne(t, doctext.Go(), doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: doctext.Inside}).Counts
}

func TestTwoPartsWrittenApartReadAsOneDocument(t *testing.T) {
	t.Parallel()
	codec := doctexttest.Renumbered(otherWriter)
	before := stored(t, codec, "One\n\nBetween\n\nTwo\n")
	todo := spliced(t, codec, before, doctext.Change{From: 0, To: 1, Blocks: newBlocks(t, "\\[TODO]: fix\n")})
	after := spliced(t, codec, todo, doctext.Change{From: 2, To: 3, Blocks: newBlocks(t, "See [TODO].\n")})
	assertStands(t, "two parts", codec, after)
	if got := typesOf(after.Tree.Children); got != "paragraph paragraph paragraph" || !strings.Contains(after.Markdown, "TODO]: fix") {
		t.Errorf("the document holds %s:\n%s", got, after.Markdown)
	}
}

func TestPartsOfOneBlock(t *testing.T) {
	t.Parallel()
	codec := doctexttest.Renumbered(otherWriter)
	row := func(text string) *pmdoc.Node {
		return newBlocks(t, "| Name | Value |\n| --- | --- |\n| "+text+" | x |\n")[0].Children[1]
	}
	child := func(markdown string) *pmdoc.Node { return newBlocks(t, markdown)[0] }
	part := func(from, to int, units ...int) doctext.Change {
		return doctext.Change{From: 1, To: 2, Inside: &doctext.Within{From: from, To: to}, Units: append([]int{}, units...)}
	}
	table, callout := tableOf(5), calloutOf(5)
	for _, test := range []struct {
		name, block string
		changed     func(block *pmdoc.Node) *pmdoc.Node
		changes     func(at func(unit int) (from, to int)) []doctext.Change
		whole       bool
	}{
		{"a row is replaced", table, func(block *pmdoc.Node) *pmdoc.Node { return withChild(block, 2, 3, row("new")) }, func(at func(int) (int, int)) []doctext.Change {
			from, to := at(2)
			return []doctext.Change{part(from, to, 2)}
		}, false},
		{"the heading is replaced", table, func(block *pmdoc.Node) *pmdoc.Node {
			return withChild(block, 0, 1, newBlocks(t, "| N | V |\n| --- | --- |\n| a | b |\n")[0].Children[0])
		}, func(at func(int) (int, int)) []doctext.Change {
			from, to := at(0)
			return []doctext.Change{part(from, to, 0)}
		}, false},
		{"rows come before the first and after the last", table, func(block *pmdoc.Node) *pmdoc.Node {
			return withChild(withChild(block, 6, 6, row("last"), row("very last")), 1, 1, row("first"))
		}, func(at func(int) (int, int)) []doctext.Change {
			first, _ := at(1)
			_, last := at(5)
			return []doctext.Change{part(first, first, 1), part(last, last, 7, 8)}
		}, false},
		{"the last rows are deleted, and one changes", table, func(block *pmdoc.Node) *pmdoc.Node {
			return withChild(withChild(block, 4, 6), 1, 2, row("new"))
		}, func(at func(int) (int, int)) []doctext.Change {
			first, next := at(1)
			from, _ := at(4)
			_, to := at(5)
			return []doctext.Change{part(first, next, 1), part(from, to)}
		}, false},
		{"a row in the middle is deleted", table, func(block *pmdoc.Node) *pmdoc.Node { return withChild(block, 3, 4) }, func(at func(int) (int, int)) []doctext.Change {
			from, to := at(3)
			return []doctext.Change{part(from, to)}
		}, false},
		{"a row is deleted and one comes in its place", table, func(block *pmdoc.Node) *pmdoc.Node { return withChild(block, 3, 4, row("new")) }, func(at func(int) (int, int)) []doctext.Change {
			from, to := at(3)
			return []doctext.Change{part(from, to), part(to, to, 3)}
		}, false},
		{"two children are replaced", callout, func(block *pmdoc.Node) *pmdoc.Node {
			return withChild(withChild(block, 0, 1, child("> quoted\n")), 3, 4, child("| a |\n| --- |\n| b |\n"))
		}, func(at func(int) (int, int)) []doctext.Change {
			first, next := at(0)
			from, to := at(3)
			return []doctext.Change{part(first, next, 0), part(from, to, 3)}
		}, false},
		{"children come before the first and after the last", callout, func(block *pmdoc.Node) *pmdoc.Node {
			return withChild(withChild(block, 5, 5, child("last\n")), 0, 0, child("# first\n"))
		}, func(at func(int) (int, int)) []doctext.Change {
			first, _ := at(0)
			_, last := at(4)
			return []doctext.Change{part(first, first, 0), part(last, last, 6)}
		}, false},
		{"a child comes after another", callout, func(block *pmdoc.Node) *pmdoc.Node { return withChild(block, 2, 2, child("new\n"), child("newer\n")) }, func(at func(int) (int, int)) []doctext.Change {
			_, to := at(1)
			return []doctext.Change{part(to, to, 2, 3)}
		}, false},
		{"the first child and the last are deleted", callout, func(block *pmdoc.Node) *pmdoc.Node { return withChild(withChild(block, 4, 5), 0, 1) }, func(at func(int) (int, int)) []doctext.Change {
			first, next := at(0)
			from, to := at(4)
			return []doctext.Change{part(first, next), part(from, to)}
		}, false},
		{"a child needs a longer fence around it", callout, func(block *pmdoc.Node) *pmdoc.Node {
			return withChild(block, 1, 2, child(":::callout{#d kind=\"note\"}\nInner\n:::\n"))
		}, func(at func(int) (int, int)) []doctext.Change {
			from, to := at(1)
			return []doctext.Change{part(from, to, 1)}
		}, true},
		{"two lists come together", strings.Replace(strings.Replace(callout, "Words 1", "- a", 1), "Words 3", "- b", 1), func(block *pmdoc.Node) *pmdoc.Node { return withChild(block, 2, 3) }, func(at func(int) (int, int)) []doctext.Change {
			from, to := at(2)
			return []doctext.Change{part(from, to)}
		}, true},
	} {
		before := stored(t, codec, "Before\n\n"+test.block+"\nAfter[^n] and [^m]\n\n[^n]: note\n")
		block := test.changed(before.Tree.Children[1])
		changes := test.changes(func(unit int) (int, int) {
			within := unitRange(t, before, 1, unit)
			return within.From, within.To
		})
		for index := range changes {
			changes[index].Blocks = []*pmdoc.Node{block}
		}
		var calls asked
		after := spliced(t, calls.of(codec), before, changes...)
		if want := wholeText(t, after.Tree.Children); after.Markdown != want {
			t.Errorf("%s: written as\n%s\nwant\n%s", test.name, after.Markdown, want)
		}
		assertStands(t, test.name, codec, after)
		if whole := slices.ContainsFunc(calls.runs, func(run doctext.Run) bool { return run.Blocks[0] == block }); whole != test.whole {
			t.Errorf("%s: the whole block is written: %t, want %t", test.name, whole, test.whole)
		}
	}
}

func TestTwoFinishedPartsOfOneBlock(t *testing.T) {
	t.Parallel()
	const markdown = "Before\n\n> One two three\n>\n> Four five\n\nAfter\n"
	before := stored(t, doctext.Go(), markdown)
	quote := newBlocks(t, "> One 2 three\n>\n> Four five and **six**\n")[0]
	for index, child := range before.Tree.Children[1].Children {
		quote.Children[index].SetID(child.ID())
	}
	quote.SetID(before.Tree.Children[1].ID())
	text := "> One two three\n>\n> Four five"
	two := strings.Index(text, "two")
	after := spliced(t, doctexttest.Failing(doctext.ErrUnavailable), before,
		doctext.Change{From: 1, To: 2, Blocks: []*pmdoc.Node{quote}, Inside: &doctext.Within{From: two, To: two + 3}, Written: &doctext.Writing{Markdown: "2", Same: true}},
		doctext.Change{From: 1, To: 2, Blocks: []*pmdoc.Node{quote}, Inside: &doctext.Within{From: len(text), To: len(text)}, Written: &doctext.Writing{Markdown: " and **six**", Same: true}, Grew: grewBetween(t, "> Four five\n", "> Four five and **six**\n")},
	)
	assertStands(t, "two parts", doctext.Go(), after)
}

func TestSpliceSaysWhatTheEditorsCodeWrote(t *testing.T) {
	t.Parallel()
	editor := doctexttest.Codec{WriterNumber: doctext.EditorWriter, EditFunc: func(context.Context, []byte) ([]byte, error) { return nil, nil }}
	before := stored(t, doctext.Go(), "First\n\n"+calloutOf(3)+"\nThird\n")
	byEditor := func(document *pmdoc.RenderedDocument) string {
		var out []string
		for _, block := range document.Layout.Blocks() {
			text := document.Markdown[block.From:block.To]
			for _, part := range block.ByEditor {
				out = append(out, text[part.From:part.To])
			}
		}
		return fmt.Sprintf("%q", out)
	}
	inFirst := doctext.Change{From: 0, To: 1, Blocks: newBlocks(t, "New\n")}
	callout := before.Tree.Children[1]
	changed := withChild(callout, 1, 2, newBlocks(t, "Other words\n")...)
	inCallout := doctext.Change{From: 1, To: 2, Blocks: []*pmdoc.Node{changed}, Inside: unitRange(t, before, 1, 1), Units: []int{1}}
	callouts := before.Layout.Blocks()[1]
	calloutText := before.Markdown[callouts.From:callouts.To]
	last := strings.Index(calloutText, "Words 2")
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(before.Tree)
	if err != nil || markdown != before.Markdown {
		t.Fatalf("the Go code writes %q (%v), want %q", markdown, err, before.Markdown)
	}
	byGo := &pmdoc.RenderedDocument{Tree: before.Tree, Markdown: markdown, Offsets: offsets, Layout: layout, Schema: before.Schema}
	wrote := func(before *pmdoc.RenderedDocument, inCallout pmdoc.Bytes) *pmdoc.RenderedDocument {
		known := *before
		known.Layout = before.Layout.WithEditorBytes(func(block int) []pmdoc.Bytes {
			return [][]pmdoc.Bytes{nil, {inCallout}, {{To: len("Third")}}}[block]
		})
		return &known
	}
	whole := pmdoc.Bytes{To: callouts.To - callouts.From}
	_, rest, _ := strings.Cut(calloutText, "Words 1")
	_, rest, _ = strings.Cut(rest, "\n")
	start, _, _ := strings.Cut(calloutText, "Words 1")
	changedText := start + "Other words\n" + rest
	for _, test := range []struct {
		name    string
		codec   doctext.Codec
		before  *pmdoc.RenderedDocument
		changes []doctext.Change
		want    []string
	}{
		{"a whole block", editor, before, []doctext.Change{inFirst}, []string{"New"}},
		{"a part of a block that something else wrote", editor, before, []doctext.Change{inFirst, inCallout}, []string{"New", "Other words"}},
		{"a part of a block that it wrote", editor, wrote(before, whole), []doctext.Change{inFirst, inCallout}, []string{"New", changedText, "Third"}},
		{"a part before one that it wrote", editor, wrote(before, pmdoc.Bytes{From: last, To: last + len("Words 2")}), []doctext.Change{inCallout}, []string{"Words 2", "Other words", "Third"}},
		{"a change that the Go code writes", doctext.Go(), wrote(byGo, whole), []doctext.Change{inCallout}, []string{"Third"}},
		{"a change that the Go code writes before it", doctext.Go(), wrote(byGo, pmdoc.Bytes{From: last, To: last + len("Words 2")}), []doctext.Change{inCallout}, []string{"Words 2", "Third"}},
	} {
		if got, want := byEditor(spliced(t, test.codec, test.before, test.changes...)), fmt.Sprintf("%q", test.want); got != want {
			t.Errorf("%s: %s, want %s", test.name, got, want)
		}
	}
}

func grewBetween(t *testing.T, was, now string) doctext.Counts {
	t.Helper()
	before, after := countsOf(t, was), countsOf(t, now)
	return doctext.Counts{Elements: after.Elements - before.Elements, Nodes: after.Nodes - before.Nodes, Cells: after.Cells - before.Cells}
}

func TestSpliceWritesAsTheWholeDocument(t *testing.T) {
	t.Parallel()
	codec := doctexttest.Renumbered(otherWriter)
	kinds := []string{
		"Words %d\n", "# Title %d\n", "- one %d\n- two\n", "1. one %d\n2. two\n", "| a | b |\n| --- | --- |\n| c | %d |\n", "```go\nx %d\n```\n",
		"> quoted %d\n", "Names [^n] %d\n", "Words \\[^m] %d\n", "[^n]: note %d\n", "[^m]: other %d\n", "- [x] done %d\n", ":::callout{kind=\"note\"}\nInside %d\n:::\n",
	}
	random := rand.New(rand.NewPCG(8402, 1))
	made := 0
	some := func(count int) []*pmdoc.Node {
		var blocks []*pmdoc.Node
		for range count {
			made++
			blocks = append(blocks, newBlocks(t, fmt.Sprintf(kinds[random.IntN(len(kinds))], made), "n")...)
		}
		return blocks
	}
	readBack := 0
	for round := range 400 {
		blocks := some(3 + random.IntN(8))
		written := writeOne(t, doctext.Go(), doctext.Run{Blocks: blocks, Place: doctext.Whole})
		read := readOne(t, doctext.Go(), doctext.Piece{Markdown: written.Markdown, Source: doctext.Stored, Place: doctext.Whole})
		before, ok := pmdoc.LayoutOf(pmdoc.ServedSchema(), written.Markdown, blocks, written.Starts, written.Offsets, pmdoc.TextCounts(read.Counts))
		if !ok {
			t.Fatalf("round %d: no layout of\n%s", round, written.Markdown)
		}
		var changes []doctext.Change
		for at := 0; at < len(blocks); {
			from := at + random.IntN(3)
			to := from + random.IntN(3)
			if to > len(blocks) {
				break
			}
			if change := (doctext.Change{From: from, To: to, Blocks: some(random.IntN(3))}); from < to || len(change.Blocks) > 0 {
				changes = append(changes, change)
			}
			at = to + 1
		}
		if len(changes) == 0 || len(changes) == 1 && changes[0].From == 0 && changes[0].To == len(blocks) && len(changes[0].Blocks) == 0 {
			continue
		}
		after := spliced(t, codec, before, changes...)
		want := writeOne(t, doctext.Go(), doctext.Run{Blocks: after.Tree.Children, Place: doctext.Whole})
		if after.Markdown != want.Markdown || !slices.Equal(writtenPlacesOf(after.Offsets), writtenPlacesOf(want.Offsets)) {
			t.Errorf("round %d: written as\n%s\nwant\n%s\nbefore\n%s", round, after.Markdown, want.Markdown, before.Markdown)
			continue
		}
		if written.Same && want.Same {
			readBack++
			assertStands(t, fmt.Sprintf("round %d", round), codec, after)
		}
	}
	if readBack < 50 {
		t.Errorf("%d rounds read back, want 50 or more", readBack)
	}
}

func TestSpliceRefusesAChangeThatIsPutTogetherWrongly(t *testing.T) {
	t.Parallel()
	before := stored(t, doctext.Go(), "Wörds\n\n| a | b |\n| --- | --- |\n| c | d |\n\nEnd\n")
	words, table := newBlocks(t, "New\n"), before.Tree.Children[1:2]
	other := newBlocks(t, "| a | b |\n| --- | --- |\n| e | f |\n")
	text := &doctext.Writing{Markdown: "New\n", Starts: []int{0}, Same: true}
	for name, changes := range map[string][]doctext.Change{
		"blocks past the end":                    {{From: 2, To: 4, Blocks: words}},
		"a negative place":                       {{From: -1, To: 1, Blocks: words}},
		"an end before its start":                {{From: 2, To: 1, Blocks: words}},
		"two changes of one block":               {{From: 0, To: 2, Blocks: words}, {From: 1, To: 2, Blocks: words}},
		"nothing in the place of nothing":        {{From: 1, To: 1}},
		"an absent block":                        {{From: 1, To: 2, Blocks: []*pmdoc.Node{nil}}},
		"no block left":                          {{From: 0, To: 3}},
		"units outside a block":                  {{From: 1, To: 2, Blocks: table, Units: []int{1}}},
		"a part without a text or units":         {{From: 1, To: 2, Blocks: table, Inside: &doctext.Within{}}},
		"a part with a text and units":           {{From: 1, To: 2, Blocks: table, Inside: &doctext.Within{}, Written: text, Units: []int{1}}},
		"a part of two blocks":                   {{From: 0, To: 2, Blocks: table, Inside: &doctext.Within{}, Written: text}},
		"a part past the end":                    {{From: 1, To: 2, Blocks: table, Inside: &doctext.Within{From: 2, To: 500}, Written: text}},
		"a part that starts inside a character":  {{From: 0, To: 1, Blocks: words, Inside: &doctext.Within{From: 2, To: 4}, Written: text}},
		"parts that overlap":                     {{From: 1, To: 2, Blocks: table, Inside: &doctext.Within{From: 0, To: 9}, Written: text}, {From: 1, To: 2, Blocks: table, Inside: &doctext.Within{From: 5, To: 12}, Written: text}},
		"parts of two new blocks":                {{From: 1, To: 2, Blocks: table, Inside: &doctext.Within{From: 0, To: 1}, Written: text}, {From: 1, To: 2, Blocks: other, Inside: &doctext.Within{From: 5, To: 12}, Written: text}},
		"units that are no stretch":              {{From: 1, To: 2, Blocks: table, Inside: &doctext.Within{}, Units: []int{1, 0}}},
		"a unit that the block has not":          {{From: 1, To: 2, Blocks: table, Inside: &doctext.Within{}, Units: []int{2}}},
		"a text without the start of its block":  {{From: 0, To: 1, Blocks: words, Written: &doctext.Writing{Markdown: "New\n", Same: true}}},
		"a text that does not end its blocks":    {{From: 0, To: 1, Blocks: newBlocks(t, "A\n\nB\n"), Written: &doctext.Writing{Markdown: "A B\n", Starts: []int{0, 2}, Same: true}}},
		"a text with a path for an id":           {{From: 0, To: 1, Blocks: words, Written: &doctext.Writing{Markdown: "New\n", Starts: []int{0}, Same: true, Offsets: []pmdoc.BlockOffset{{ID: "/0", Type: "paragraph", To: 3}}}}},
		"a text without the place of its block":  {{From: 0, To: 1, Blocks: words, Written: &doctext.Writing{Markdown: "New\n", Starts: []int{0}, Same: true}}},
		"an empty text of a paragraph":           {{From: 0, To: 1, Blocks: words, Written: &doctext.Writing{Starts: []int{0}, Same: true}}},
		"a part with an offset past its end":     {{From: 0, To: 1, Blocks: words, Inside: &doctext.Within{}, Written: &doctext.Writing{Markdown: "x", Same: true, Offsets: []pmdoc.BlockOffset{{ID: words[0].ID(), To: 9}}}}},
		"a part with the place of a strange one": {{From: 0, To: 1, Blocks: words, Inside: &doctext.Within{}, Written: &doctext.Writing{Markdown: "x", Same: true, Offsets: []pmdoc.BlockOffset{{ID: "strange", To: 1}}}}},
	} {
		if after, err := doctext.Splice(t.Context(), doctexttest.Failing(doctext.ErrUnavailable), before, changes); after != nil || !errors.Is(err, doctext.ErrRequest) {
			t.Errorf("%s: %v, %v; want %v", name, after, err, doctext.ErrRequest)
		}
	}
}

func TestSpliceBlocksNamesWhatItsReadersLack(t *testing.T) {
	t.Parallel()
	before := stored(t, doctext.Go(), "Names [^n]\n\nWords\n\nAlso [^n]\n\n[^n]: note\n\nEnd\n")
	before.Tree = nil
	lacking := func(int) (*pmdoc.Node, error) { return nil, doctext.ErrNeedBlocks }
	changes := []doctext.Change{{From: 3, To: 4}}
	_, err := doctext.SpliceBlocks(t.Context(), doctexttest.Failing(doctext.ErrUnavailable), before, changes, lacking, lacking)
	var need *doctext.NeedBlocks
	if !errors.As(err, &need) || !errors.Is(err, doctext.ErrNeedBlocks) || !slices.Equal(need.Now, []int{0, 2}) {
		t.Fatalf("a splice without its blocks: %v, want %v for the blocks 0 and 2", err, doctext.ErrNeedBlocks)
	}
	held := map[int]*pmdoc.Node{0: newBlocks(t, "Names \\[^n]\n")[0], 2: newBlocks(t, "Also \\[^n]\n")[0]}
	after, err := doctext.SpliceBlocks(t.Context(), doctexttest.Renumbered(otherWriter), before, changes, func(index int) (*pmdoc.Node, error) { return held[index], nil }, lacking)
	if err != nil || after.Tree != nil {
		t.Fatalf("the splice with its blocks: %+v, %v", after, err)
	}
	fresh := stored(t, doctext.Go(), after.Markdown)
	if got, want := typesOf(fresh.Tree.Children), "paragraph paragraph paragraph paragraph"; got != want || after.Layout.Reading() != fresh.Layout.Reading() {
		t.Errorf("the text reads as %s, want %s:\n%s", got, want, after.Markdown)
	}
}

func TestSpliceKeepsTheCodecsAnswersApart(t *testing.T) {
	t.Parallel()
	before := stored(t, doctext.Go(), "One\n\nTwo\n")
	change := doctext.Change{From: 0, To: 1, Blocks: newBlocks(t, "New\n")}
	answering := func(writing doctext.Writing) doctext.Codec {
		return doctexttest.Codec{WriterNumber: otherWriter, WriteFunc: func(context.Context, []doctext.Run) ([]doctext.Writing, error) {
			return []doctext.Writing{writing}, nil
		}}
	}
	after := spliced(t, answering(doctext.Writing{Markdown: "N e w\n", Starts: []int{0}, Refused: pmdoc.ErrMisreadRendering}), before, change)
	if after.Markdown != "N e w\n\nTwo\n" || after.Layout.Reading().Known() {
		t.Errorf("a part that reads otherwise gives %q with the reading %+v, want its text and no reading", after.Markdown, after.Layout.Reading())
	}
	for want, codec := range map[error]doctext.Codec{
		pmdoc.ErrUnknownElement: answering(doctext.Writing{Refused: pmdoc.ErrUnknownElement}),
		doctext.ErrLimit:        doctexttest.Failing(doctext.ErrLimit),
		doctext.ErrWriteWhole:   answering(doctext.Writing{Markdown: "", Starts: []int{0}, Same: true}),
	} {
		if after, err := doctext.Splice(t.Context(), codec, before, []doctext.Change{change}); after != nil || !errors.Is(err, want) {
			t.Errorf("the splice gives %v, %v; want %v", after, err, want)
		}
	}
}

func TestTheGoCodeSplicesAsItsLayoutDoes(t *testing.T) {
	t.Parallel()
	doc := documentOf(newBlocks(t, "Before\n\n"+tableOf(5)+"\nAfter\n"))
	markdown, offsets, layout, err := pmdoc.RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	before := &pmdoc.RenderedDocument{Tree: doc, Markdown: markdown, Offsets: offsets, Layout: layout, Schema: pmdoc.ServedSchema()}
	row := newBlocks(t, "| a | b |\n| --- | --- |\n| new | x |\n")[0].Children[1]
	block := withChild(doc.Children[1], 2, 3, row)
	inside := unitRange(t, before, 1, 2)
	after := spliced(t, doctext.Go(), before,
		doctext.Change{From: 0, To: 1, Blocks: newBlocks(t, "First\n\nSecond\n")},
		doctext.Change{From: 1, To: 2, Blocks: []*pmdoc.Node{block}, Inside: inside, Units: []int{2}},
	)
	if want := wholeText(t, after.Tree.Children); after.Markdown != want {
		t.Errorf("written as\n%s\nwant\n%s", after.Markdown, want)
	}
	rule := stored(t, doctext.Go(), "Words\n\nMore\n")
	if after, err := doctext.Splice(t.Context(), doctext.Go(), rule, []doctext.Change{{From: 0, To: 1, Blocks: newBlocks(t, "New\n")}}); !errors.Is(err, doctext.ErrWriteWhole) {
		t.Errorf("a stored text that the Go code did not lay out: %v, %v; want %v", after, err, doctext.ErrWriteWhole)
	}
}

func TestUnitRangeIsWhereARowOrAChildStands(t *testing.T) {
	t.Parallel()
	const table, callout = "a | b\n--- | ---\nc | d\n| e | f |", ":::callout{#c kind=\"note\"}\n- one\n- two\n\n| a |\n| --- |\n| b |\n\nEnd\n:::"
	document := stored(t, doctext.Go(), table+"\n\n"+callout+"\n\nWords | more\n")
	withoutTree := *document
	withoutTree.Tree = nil
	for _, row := range []struct {
		place pmdoc.UnitPlace
		want  string
		ok    bool
	}{
		{pmdoc.UnitPlace{Block: 0}, table, true},
		{pmdoc.UnitPlace{Block: 0, Inside: []int{0}}, "a | b\n--- | ---", true},
		{pmdoc.UnitPlace{Block: 0, Inside: []int{2}}, "| e | f |", true},
		{pmdoc.UnitPlace{Block: 0, Inside: []int{3}}, "", false},
		{pmdoc.UnitPlace{Block: 1, Inside: []int{0}}, "- one\n- two", true},
		{pmdoc.UnitPlace{Block: 1, Inside: []int{1}}, "| a |\n| --- |\n| b |", true},
		{pmdoc.UnitPlace{Block: 1, Inside: []int{2}}, "End", true},
		{pmdoc.UnitPlace{Block: 1, Inside: []int{1, 1}}, "", false},
		{pmdoc.UnitPlace{Block: 2, Inside: []int{0}}, "", false},
		{pmdoc.UnitPlace{Block: 3}, "", false},
	} {
		for _, document := range []*pmdoc.RenderedDocument{document, &withoutTree} {
			from, to, ok := document.UnitRange(row.place)
			if ok != row.ok {
				t.Errorf("%+v, with a tree %t: %d to %d, %t; want %t", row.place, document.Tree != nil, from, to, ok, row.ok)
				continue
			}
			if ok {
				if block := document.Layout.Blocks()[row.place.Block]; document.Markdown[block.From:block.To][from:to] != row.want {
					t.Errorf("%+v, with a tree %t: %q, want %q", row.place, document.Tree != nil, document.Markdown[block.From:block.To][from:to], row.want)
				}
			}
		}
	}
}
