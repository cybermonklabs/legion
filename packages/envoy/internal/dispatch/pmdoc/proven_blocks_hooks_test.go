//go:build testhooks

package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

type textRead struct{ whole, parts []int }

func (r textRead) bytes() int {
	read := 0
	for _, bytes := range slices.Concat(r.whole, r.parts) {
		read += bytes
	}
	return read
}

func readByAnEdit(t *testing.T, start *RenderedDocument, operations []*Node, kept *WrittenReadBack) textRead {
	t.Helper()
	last, ok := readWhole(t, "the edited document", operations[len(operations)-1])
	if !ok {
		t.Fatal("the edited document has no Markdown")
	}
	var read textRead
	stopWhole := CountReadBacksForTest(func(bytes int) { read.whole = append(read.whole, bytes) })
	stopParts := CountPartReadsForTest(func(bytes int) { read.parts = append(read.parts, bytes) })
	defer stopWhole()
	defer stopParts()
	before := start.Tree
	for index, after := range operations {
		if err := RefuseMisreadWrite(before, after, kept); err != nil {
			t.Fatalf("operation %d: %v", index, err)
		}
		before = after
	}
	if start.ReadChanges(last, start.RunsTo(last.Tree)).Known() {
		return read
	}
	if verdict, err := RefuseMisreadStored(start.Tree, start.Markdown, last.Tree, last.Markdown, kept); err != nil || verdict.Refusal != nil {
		t.Fatalf("the edit is refused: %+v, %v", verdict.Refusal, err)
	}
	return read
}

//nolint:paralleltest // it counts the read-backs of the whole process (CountReadBacksForTest, CountPartReadsForTest).
func TestAnEditReadsNoMoreTextThanOneThatKnowsNothing(t *testing.T) {
	paragraphs := func(count int) string {
		return strings.Repeat("A paragraph that no operation names.\n\n", count)
	}
	items := func(marker string, count int) string {
		return strings.Repeat(marker+" An item of the list.\n", count) + "\n"
	}
	rows := func(count int) string {
		return "| Entry | Notes |\n| --- | --- |\n" + strings.Repeat("| An entry | of the table |\n", count) + "\n"
	}
	add := func(at int, markdown string) func(*Node) {
		return func(doc *Node) { doc.Children = slices.Insert(doc.Children, at, parsedDoc(t, markdown).Children...) }
	}
	remove := func(at int) func(*Node) {
		return func(doc *Node) { doc.Children = slices.Delete(doc.Children, at, at+1) }
	}
	addRow := func(at int) func(*Node) {
		return func(doc *Node) {
			table := *doc.Children[at]
			table.Children = append(slices.Clone(table.Children), parsedDoc(t, rows(1)).Children[0].Children[1])
			doc.Children[at] = &table
		}
	}
	container := func(children int) string {
		return ":::plan_task{#t1}\n" + paragraphs(children) + "The last child.\n:::\n\n"
	}
	addChild := func(at, child int) func(*Node) {
		return func(doc *Node) {
			edited := *doc.Children[at]
			edited.Children = slices.Insert(slices.Clone(edited.Children), child, parsedDoc(t, "Added.\n").Children[0])
			doc.Children[at] = &edited
		}
	}
	tableInPlaceOf := func(at, count int) func(*Node) {
		return func(doc *Node) { doc.Children[at] = parsedDoc(t, rows(count)).Children[0] }
	}
	type edit = []func(*Node)
	for _, test := range []struct {
		name, before string
		operations   edit
		whole        int
		byBlocks     bool
	}{
		{"a small change", paragraphs(40), edit{add(20, "Added.\n")}, 0, true},
		{"a list that turns the marker of the next one, two fifths of the document", "Intro.\n\n" + items("-", 45) + paragraphs(36), edit{add(1, "- z\n")}, 0, true},
		{"the same before three lists of one kind", "Intro.\n\n" + items("-", 15) + items("*", 15) + items("-", 15) + paragraphs(36), edit{add(1, "- z\n")}, 0, true},
		{"a paragraph between two lists of one kind, two fifths of the document", items("-", 20) + items("*", 25) + paragraphs(36), edit{add(1, "Added.\n")}, 0, true},
		{"a paragraph deleted between them", items("-", 20) + "Between.\n\n" + items("-", 25) + paragraphs(36), edit{remove(1)}, 0, true},
		{"a list that turns one of 60%", "Intro.\n\n" + items("-", 60) + paragraphs(20), edit{add(1, "- z\n")}, 1, false},
		{"a paragraph beside a long address", "[link](https://example.com/" + strings.Repeat("a", 1024) + ")\n\nEnd.\n", edit{add(1, "New.\n")}, 1, false},
		{"a row of a table that is most of the document", "Before.\n\n" + rows(400) + "After.\n", edit{addRow(1)}, 0, true},
		{"a paragraph beside that table", "Before.\n\n" + rows(400) + "After.\n", edit{add(2, "Added.\n")}, 0, true},
		{"another table in the place of that table", "Before.\n\n" + rows(400) + "After.\n", edit{tableInPlaceOf(1, 300)}, 1, false},
		{"a row of the table of a short document", "Before.\n\n" + rows(1), edit{addRow(1)}, 1, false},
		{"a child of a container that is most of the document", "Before.\n\n" + container(400) + "After.\n", edit{addChild(1, 200)}, 0, true},
		{"rows of that table and children of a container", "Before.\n\n" + rows(200) + container(200) + "After.\n", edit{addRow(1), addChild(2, 50), addRow(1), addChild(2, 150)}, 0, true},
		{"a paragraph of a document with a footnote", paragraphs(40) + "See[^1].\n\n[^1]: There.\n", edit{add(5, "Added.\n")}, 0, true},
		{"a paragraph beside a reference to that footnote", paragraphs(40) + "See[^1].\n\n[^1]: There.\n", edit{add(40, "Added.\n"), add(41, "And[^1].\n")}, 0, true},
		{"a footnote's definition that goes, and a paragraph", paragraphs(40) + "See.\n\n[^1]: There.\n", edit{remove(41), add(5, "Added.\n")}, 2, false},
		{"a row of a small table", paragraphs(40) + rows(5), edit{addRow(40)}, 0, true},
		{"a long text in a short document", paragraphs(10), edit{add(5, paragraphs(90))}, 0, true},
		{"small changes and a large one", "Before.\n\n" + rows(40) + paragraphs(20), edit{add(22, "Added.\n"), add(12, "Added.\n"), addRow(1)}, 0, true},
		{"small changes that grow past half of the document", paragraphs(40), edit{add(5, "Added.\n"), add(15, "Added.\n"), add(25, "Added.\n"), add(35, "Added.\n"), add(1, paragraphs(3)), remove(9), remove(13), remove(20), remove(24), remove(30), remove(33)}, 1, true},
		{"a large change and a small one", "Before.\n\n" + rows(40) + paragraphs(20), edit{tableInPlaceOf(1, 30), add(12, "Added.\n")}, 2, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			start, ok := readWhole(t, test.name, parsedDoc(t, test.before))
			if !ok || !start.Layout.reading.Known() {
				t.Fatal("the document does not read back as written")
			}
			var operations []*Node
			for before := start.Tree; len(operations) < len(test.operations); before = operations[len(operations)-1] {
				after := &Node{Type: before.Type, Attrs: before.Attrs, Children: slices.Clone(before.Children)}
				test.operations[len(operations)](after)
				operations = append(operations, after)
			}

			read, unknowing := readByAnEdit(t, start, operations, ReadBacksOf(start.Tree, start)), readByAnEdit(t, start, operations, &WrittenReadBack{})

			if len(read.whole) != test.whole || (len(read.parts) > 0) != test.byBlocks {
				t.Errorf("the edit read %d whole documents and %d parts, want %d, and parts: %t", len(read.whole), len(read.parts), test.whole, test.byBlocks)
			}
			if read.bytes() > unknowing.bytes() {
				t.Errorf("the edit read %+v, %d bytes; one that knows nothing reads %+v, %d bytes", read, read.bytes(), unknowing, unknowing.bytes())
			}
		})
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (CountReadBacksForTest, CountPartReadsForTest).
func TestADrawnEditReadsNoMoreTextThanOneThatKnowsNothing(t *testing.T) {
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7430, 5))}
	edits, byBlocks, whole, spared := 0, 0, 0, 0
	for index, source := range joinedCorpora(t, editor.mint) {
		start, ok := readWhole(t, fmt.Sprintf("corpus %d", index), source)
		if !ok || !start.Layout.reading.Known() {
			continue
		}
		for draw := range 4 {
			var operations []*Node
			var made []string
			for before, written := start.Tree, start.Markdown; len(operations) <= draw; {
				edited, kinds := editor.edit(before, 1)
				after := sharingUnchangedBlocks(before, edited)
				if after.Validate() != nil || RefuseMisreadWrite(before, after, nil) != nil {
					break
				}
				text, err := Render(after)
				if err != nil || text == written {
					break
				}
				operations, made, before, written = append(operations, after), append(made, fmt.Sprint(kinds)), after, text
			}
			if len(operations) == 0 {
				continue
			}
			edits++
			read, unknowing := readByAnEdit(t, start, operations, ReadBacksOf(start.Tree, start)), readByAnEdit(t, start, operations, &WrittenReadBack{})
			if len(read.whole) < len(unknowing.whole) {
				byBlocks++
			}
			if len(read.whole) > 0 {
				whole++
			}
			spared += unknowing.bytes() - read.bytes()
			if read.bytes() > unknowing.bytes() {
				t.Errorf("corpus %d, %v: the edit read %+v, %d bytes; one that knows nothing reads %+v, %d bytes", index, made, read, read.bytes(), unknowing, unknowing.bytes())
			}
		}
	}
	t.Logf("%d edits: %d read fewer whole documents, %d read one or more, and they spared %d bytes", edits, byBlocks, whole, spared)
	if edits < 400 || byBlocks*3 < edits || whole*20 < edits {
		t.Errorf("%d edits, %d of which read fewer whole documents and %d one or more; want 400, a third and a twentieth", edits, byBlocks, whole)
	}
}
