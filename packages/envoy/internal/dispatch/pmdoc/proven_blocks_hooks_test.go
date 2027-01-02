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

type editStep struct {
	change          func(*Node)
	settles, judged bool
}

func (s editStep) after(before *Node, kept *WrittenReadBack) *Node {
	after := &Node{Type: before.Type, Attrs: before.Attrs, Children: slices.Clone(before.Children)}
	s.change(after)
	if !s.settles {
		return after
	}
	first, last := 0, len(after.Children)-1
	for first < last && first < len(before.Children) && before.Children[first] == after.Children[first] {
		first++
	}
	for moved := len(before.Children) - len(after.Children); last > first && last+moved >= 0 && before.Children[last+moved] == after.Children[last]; last-- {
	}
	return AgreeWithReadBack(before, after, first, last, false, kept)
}

func readByAnEdit(t *testing.T, start *RenderedDocument, steps []editStep, kept *WrittenReadBack) (*Node, textRead) {
	t.Helper()
	var read textRead
	stopWhole := CountReadBacksForTest(func(bytes int) { read.whole = append(read.whole, bytes) })
	stopParts := CountPartReadsForTest(func(bytes int) { read.parts = append(read.parts, bytes) })
	defer stopWhole()
	defer stopParts()
	edited, proven := start.Tree, start.Tree.Children
	for index, step := range steps {
		before := edited
		if kept.proven != nil && kept.proven.blocks != nil {
			proven = kept.proven.blocks
		}
		edited = step.after(before, kept)
		if !step.judged {
			continue
		}
		if err := RefuseMisreadWrite(before, edited, kept); err != nil {
			t.Fatalf("operation %d: %v", index, err)
		}
	}
	operated := edited
	edited = SettleDerived(start.Tree, edited, ReadBackBlock)
	markdown, offsets, layout, err := RenderWithLayout(edited)
	if err != nil {
		t.Fatal(err)
	}
	last := kept
	if kept.proven == nil {
		last = nil
	}
	places := placesChanged(start.Tree.Children, edited.Children)
	follows := steps[len(steps)-1].judged && len(read.whole) == 0 && edited.EqualWithBlockIDs(operated) && changedAll(start.Tree.Children, proven, edited.Children, places)
	parts := len(read.parts)
	known := start.ReadChanges(&RenderedDocument{Tree: edited, Markdown: markdown, Offsets: offsets, Layout: layout}, start.RunsTo(edited), last).Known()
	if again := read.parts[parts:]; follows && (!known || len(again) > len(places)) {
		t.Errorf("after the last operation has read the parts %v, the changed blocks decide the edit: %t, and its check reads the parts %v, want it decided by them and at most the old text of each of the %d changed places read; the edit makes\n%s\nto\n%s", read.parts[:parts], known, again, len(places), start.Markdown, markdown)
	}
	if known {
		return edited, read
	}
	if verdict, err := RefuseMisreadStored(start.Tree, start.Markdown, edited, markdown, kept); err != nil || verdict.Refusal != nil {
		t.Fatalf("the edit is refused: %+v, %v", verdict.Refusal, err)
	}
	return edited, read
}

func changedAll(start, proven, edited []*Node, places []changedPlace) bool {
	held := make(map[*Node]bool, len(start))
	for _, block := range start {
		held[block] = true
	}
	return !slices.ContainsFunc(proven, func(block *Node) bool { return !held[block] }) &&
		slices.EqualFunc(placesChanged(proven, edited), places, func(own, all changedPlace) bool { return own.next == all.next })
}

func compareReads(t *testing.T, name string, start *RenderedDocument, steps []editStep) (read, unknowing textRead) {
	t.Helper()
	edited, read := readByAnEdit(t, start, steps, ValidDocument{doc: start.Tree}.ReadBacksOf(start))
	want, unknowing := readByAnEdit(t, start, steps, &WrittenReadBack{})
	if !edited.Equal(want) {
		t.Errorf("%s: the edit that reads its blocks stores\n%s\nwant\n%s", name, renderedMarkdown(t, edited), renderedMarkdown(t, want))
	}
	if read.bytes() > unknowing.bytes() {
		t.Errorf("%s: the edit read %+v, %d bytes; one that knows nothing reads %+v, %d bytes, where it makes\n%s\nto\n%s", name, read, read.bytes(), unknowing, unknowing.bytes(), start.Markdown, renderedMarkdown(t, edited))
	}
	unread, layout := *start, *start.Layout
	layout.reading = TextReading{}
	unread.Layout = &layout
	_, alone := readByAnEdit(t, &unread, steps, &WrittenReadBack{})
	edited, going := readByAnEdit(t, &unread, steps, ValidDocument{doc: start.Tree}.ReadBacksOf(&unread))
	if !edited.Equal(want) {
		t.Errorf("%s: the edit that goes on from its first whole text stores\n%s\nwant\n%s", name, renderedMarkdown(t, edited), renderedMarkdown(t, want))
	}
	if going.bytes() > alone.bytes() {
		t.Errorf("%s: the edit that goes on from its first whole text read %+v, %d bytes; one that knows nothing reads %+v, %d bytes, where it makes\n%s\nto\n%s", name, going, going.bytes(), alone, alone.bytes(), start.Markdown, renderedMarkdown(t, edited))
	}
	return read, unknowing
}

//nolint:paralleltest // it counts the read-backs of the whole process (CountReadBacksForTest, CountPartReadsForTest).
func TestAnEditReadsNoMoreTextThanOneThatKnowsNothing(t *testing.T) {
	const emptied = "A paragraph that somebody emptied."
	paragraphs := func(count int) string {
		return strings.Repeat("A paragraph that no operation names.\n\n", count)
	}
	items := func(marker string, count int) string {
		return strings.Repeat(marker+" An item of the list.\n", count) + "\n"
	}
	rows := func(count int) string {
		return "| Entry | Notes |\n| --- | --- |\n" + strings.Repeat("| An entry | of the table |\n", count) + "\n"
	}
	undefined := func(markdown string) []*Node {
		return slices.DeleteFunc(parsedDoc(t, markdown).Children, func(block *Node) bool { return block.Type == "footnote_definition" })
	}
	insert := func(at int, markdown string) editStep {
		return editStep{change: func(doc *Node) { doc.Children = slices.Insert(doc.Children, at, undefined(markdown)...) }, judged: true}
	}
	define := func(at int, markdown string) editStep {
		return editStep{change: func(doc *Node) { doc.Children = slices.Insert(doc.Children, at, parsedDoc(t, markdown).Children...) }, judged: true}
	}
	replace := func(at int, markdown string) editStep {
		return editStep{change: func(doc *Node) { doc.Children = slices.Replace(doc.Children, at, at+1, undefined(markdown)...) }, judged: true}
	}
	remove := func(at int) editStep {
		return editStep{change: func(doc *Node) { doc.Children = slices.Delete(doc.Children, at, at+1) }, judged: true}
	}
	word := func(at int) editStep {
		return editStep{change: func(doc *Node) {
			paragraph := *doc.Children[at]
			paragraph.Children = append([]*Node{{Type: "text", Text: "Changed. "}}, paragraph.Children...)
			doc.Children[at] = &paragraph
		}}
	}
	intoItem := func(from, list int) editStep {
		return editStep{change: func(doc *Node) {
			holder, item := *doc.Children[list], *doc.Children[list].Children[0]
			item.Children = append(slices.Clone(item.Children), doc.Children[from])
			holder.Children = []*Node{&item}
			doc.Children[list] = &holder
			doc.Children = slices.Delete(doc.Children, from, from+1)
		}, judged: true}
	}
	both := func(first, second editStep) editStep {
		return editStep{change: func(doc *Node) {
			first.change(doc)
			second.change(doc)
		}, judged: true}
	}
	grow := func(at int, markdown string) editStep {
		return editStep{change: func(doc *Node) {
			block, added := *doc.Children[at], parsedDoc(t, markdown).Children[0].Children
			block.Children = append(slices.Clone(block.Children), added[len(added)-1])
			doc.Children[at] = &block
		}, judged: true}
	}
	item := func(at int) editStep {
		step := grow(at, "- Added.\n")
		step.settles = true
		return step
	}
	row := func(at int) editStep { return grow(at, rows(1)) }
	container := func(children int) string {
		return ":::plan_task{#t1}\n" + paragraphs(children) + "The last child.\n:::\n\n"
	}
	child := func(at, place int) editStep {
		return editStep{change: func(doc *Node) {
			block := *doc.Children[at]
			block.Children = slices.Insert(slices.Clone(block.Children), place, parsedDoc(t, "Added.\n").Children[0])
			doc.Children[at] = &block
		}, judged: true}
	}
	tableInPlaceOf := func(at, count int) editStep {
		return editStep{change: func(doc *Node) { doc.Children[at] = parsedDoc(t, rows(count)).Children[0] }, judged: true}
	}
	cutSecondParagraph := editStep{change: func(doc *Node) {
		list := *doc.Children[1]
		first := *list.Children[0]
		first.Children = first.Children[:1]
		list.Children = slices.Replace(slices.Clone(list.Children), 0, 1, &first)
		doc.Children[1] = &list
	}}
	lineBreak := func(at int) editStep {
		return editStep{change: func(doc *Node) {
			doc.Children = slices.Insert(doc.Children, at, &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some("line-break")}, Children: []*Node{{Type: "hardbreak"}}})
		}}
	}
	moveDown := func(at int) editStep {
		return editStep{change: func(doc *Node) { doc.Children[at], doc.Children[at+1] = doc.Children[at+1], doc.Children[at] }}
	}
	insertedEach := func(step int) (steps []editStep) {
		for at := 39; at > 0; at -= step {
			steps = append(steps, insert(at, "Added.\n"))
		}
		return steps
	}
	long := strings.Repeat("A long paragraph. ", 40) + "\n\n"
	notes := func(form string, from, to int) string {
		written := make([]string, 0, to-from)
		for note := from; note < to; note++ {
			written = append(written, fmt.Sprintf(form, note))
		}
		return strings.Join(written, "")
	}
	see := func(from, to int) string { return "See" + notes("[^n%d]", from, to) + "\n\n" }
	definitions := notes("[^n%d]: A.\n\n", 0, 90)
	footnotesBehind := func(count int) string { return paragraphs(count) + see(0, 90) + definitions }
	footnotes := footnotesBehind(5)
	apart := paragraphs(10) + see(0, 45) + paragraphs(12) + see(45, 90) + paragraphs(10) + definitions
	twoFootnotes := paragraphs(40) + "See[^1].\n\nBetween.\n\n[^1]: There.\n\n[^2]: Here.\n"
	for _, test := range []struct {
		name, before string
		steps        []editStep
		whole        int
		byBlocks     bool
	}{
		{"a small change", paragraphs(40), []editStep{insert(20, "Added.\n")}, 0, true},
		{"a list that turns the marker of the next one", "Intro.\n\n" + items("-", 5) + paragraphs(36), []editStep{insert(1, "- z\n")}, 1, false},
		{"a long list that turns the marker of a short one", "Intro.\n\n" + items("-", 2) + paragraphs(3), []editStep{insert(1, items("-", 190))}, 1, false},
		{"a long list that turns it and a long paragraph before it", "Intro.\n\n" + items("-", 2) + paragraphs(3), []editStep{insert(1, items("-", 190)), insert(1, paragraphs(100))}, 2, false},
		{"a paragraph between two lists of one kind", items("-", 2) + items("*", 2) + paragraphs(36), []editStep{insert(1, "Added.\n")}, 1, false},
		{"a paragraph deleted between them", items("-", 2) + "Between.\n\n" + items("-", 2) + paragraphs(36), []editStep{remove(1)}, 1, false},
		{"a paragraph beside a long address", "[link](https://example.com/" + strings.Repeat("a", 1024) + ")\n\nEnd.\n", []editStep{insert(1, "New.\n")}, 1, false},
		{"a row of a table that is most of the document", "Before.\n\n" + rows(400) + "After.\n", []editStep{row(1)}, 0, true},
		{"a paragraph beside that table", "Before.\n\n" + rows(400) + "After.\n", []editStep{insert(2, "Added.\n")}, 0, true},
		{"another table in the place of that table", "Before.\n\n" + rows(400) + "After.\n", []editStep{tableInPlaceOf(1, 300)}, 1, false},
		{"a row of the table of a short document", "Before.\n\n" + rows(1), []editStep{row(1)}, 1, false},
		{"a child of a container that is most of the document", "Before.\n\n" + container(400) + "After.\n", []editStep{child(1, 200)}, 0, true},
		{"rows of that table and children of a container", "Before.\n\n" + rows(200) + container(200) + "After.\n", []editStep{row(1), child(2, 50), row(1), child(2, 150)}, 0, true},
		{"a paragraph of a document with a footnote", paragraphs(40) + "See[^1].\n\n[^1]: There.\n", []editStep{insert(5, "Added.\n")}, 0, true},
		{"a paragraph beside a reference to that footnote", paragraphs(40) + "See[^1].\n\n[^1]: There.\n", []editStep{insert(40, "Added.\n"), insert(41, "And[^1].\n")}, 0, true},
		{"a footnote's definition that goes, and a paragraph", paragraphs(40) + "See.\n\n[^1]: There.\n", []editStep{remove(41), insert(5, "Added.\n")}, 2, false},
		{"a row of a small table", paragraphs(40) + rows(5), []editStep{row(40)}, 0, true},
		{"a long text in a short document", paragraphs(10), []editStep{insert(5, paragraphs(90))}, 0, true},
		{"two long texts side by side", paragraphs(10), []editStep{insert(5, paragraphs(90)), insert(5, paragraphs(90))}, 0, true},
		{"small changes and a large one", "Before.\n\n" + rows(40) + paragraphs(20), []editStep{insert(22, "Added.\n"), insert(12, "Added.\n"), row(1)}, 0, true},
		{"small changes that grow past half of the document", paragraphs(40), insertedEach(3), 3, true},
		{"a large change and a small one", "Before.\n\n" + rows(40) + paragraphs(20), []editStep{tableInPlaceOf(1, 30), insert(12, "Added.\n")}, 2, false},
		{"a paragraph beside a container that begins and ends with a list", "Before.\n\n:::callout{#c1}\n- a\n\nMiddle.\n\n- b\n:::\n\n" + paragraphs(40), []editStep{insert(1, "Added.\n")}, 0, true},
		{"a child of a container that is most of the document, beside code that shares its fence", "Before.\n\n::::callout{#c1}\n" + paragraphs(200) + "```\n:::\n```\n\nLast.\n::::\n\nAfter.\n", []editStep{child(1, 50)}, 1, false},
		{"a paragraph of a short document with many footnotes", footnotes, []editStep{insert(1, "Added.\n")}, 0, true},
		{"a paragraph beside the references to them", footnotes, []editStep{insert(5, "Added.\n")}, 1, false},
		{"a paragraph beside the references to them, which are less than half of the document", footnotesBehind(45), []editStep{insert(45, "Added.\n")}, 0, true},
		{"a paragraph beside the references to them, which are a little more than half", footnotesBehind(35), []editStep{insert(35, "Added.\n")}, 1, false},
		{"a word in each of two paragraphs that name half of them each", apart, []editStep{word(10), word(23)}, 1, false},
		{"one operation on both of those paragraphs", apart, []editStep{both(word(10), word(23))}, 1, false},
		{"a long text that names another footnote than the paragraph behind it", twoFootnotes, []editStep{insert(40, paragraphs(300)+"And[^2].\n\n[^2]: Here.\n")}, 0, true},
		{"a long text in place of a paragraph that names a footnote", twoFootnotes, []editStep{replace(40, paragraphs(300))}, 0, true},
		{"a long text where an operation before it took the paragraph that names a footnote", twoFootnotes, []editStep{remove(40), insert(40, paragraphs(300)+"And[^2].\n\n[^2]: Here.\n")}, 0, true},
		{"a long text before a container whose code decides how long its fence is", "Lead.\n\n::::callout{#c1}\nFirst.\n\n```\n:::\n```\n\nLast.\n::::\n\n" + paragraphs(6), []editStep{insert(1, paragraphs(60))}, 0, true},
		{"a long text before a container that opens with an empty paragraph", "Lead.\n\n:::plan_task{#p1}\n" + emptied + "\n\nOne.\n\nTwo.\n\nThree.\n:::\n\n" + paragraphs(6), []editStep{insert(1, paragraphs(60))}, 0, true},
		{"a footnote's definition that moves into a list, where each of its lines is longer", "Lead.\n\n[^a]: Note.\n\n    ```\n" + strings.Repeat("    x\n", 50) + "    ```\n\n" + paragraphs(22) + "- Item.\n\n" + paragraphs(2), []editStep{intoItem(1, 24)}, 1, false},
		{"a long second definition of one label", "Lead.\n\n[^a]: x\n\n" + paragraphs(6), []editStep{define(1, "[^a]: "+strings.Repeat("A long note. ", 160)+"\n")}, 1, false},
		{"a word beside the references to them", footnotes, []editStep{word(4)}, 1, false},
		{"a paragraph of that document that comes to hold the mark of one", footnotes, []editStep{insert(1, "Added[^n1].\n")}, 0, true},
		{"a callout of that document whose title holds it", footnotes, []editStep{insert(1, ":::callout{title=\"[^n1]\"}\nAdded.\n:::\n")}, 0, true},
		{"a paragraph beside a callout whose title holds the mark of the only footnote", paragraphs(40) + ":::callout{#c1 title=\"[^1]\"}\nHere.\n:::\n\nSee[^1].\n\n[^1]: There.\n", []editStep{insert(40, "Added.\n"), insert(41, "Added.\n")}, 0, true},
		{"a word in a large paragraph, then an item in a large list", "Before.\n\n" + long + paragraphs(5) + items("-", 32) + paragraphs(18), []editStep{word(1), item(7)}, 1, false},
		{"a word in a paragraph, then an item in a list", paragraphs(40) + items("-", 5) + paragraphs(5), []editStep{word(3), item(40)}, 0, true},
		{"an item in each of two lists", items("-", 31) + long + items("-", 65) + "End.\n", []editStep{item(0), item(2)}, 1, true},
		{"an item behind a paragraph of a line break", paragraphs(40) + items("-", 5) + paragraphs(5), []editStep{lineBreak(3), item(41)}, 1, false},
		{"a paragraph moved behind a list whose marker it turns, and one added at the end", "- a\n\nBetween.\n\n- b\n\n" + paragraphs(20), []editStep{moveDown(1), insert(23, "Added.\n")}, 1, false},
		{"an item beside one that has lost its second paragraph", "Before.\n\n- One.\n\n  Two.\n- Three.\n- Four.\n\n" + paragraphs(30), []editStep{cutSecondParagraph, item(1)}, 3, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			before := parsedDoc(t, test.before)
			Walk(before, func(node *Node) bool {
				if node.Type == "paragraph" && TextContent(node) == emptied {
					node.Children = nil
				}
				return true
			})
			start, ok := readWhole(t, test.name, before)
			if !ok || !start.Layout.reading.Known() {
				t.Fatal("the document does not read back as written")
			}

			read, _ := compareReads(t, test.name, start, test.steps)

			if len(read.whole) != test.whole || (len(read.parts) > 0) != test.byBlocks {
				t.Errorf("the edit read whole documents of %v bytes and parts of %v, want %d documents, and parts: %t", read.whole, read.parts, test.whole, test.byBlocks)
			}
		})
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (CountReadBacksForTest, CountPartReadsForTest).
func TestAnOperationReadsNoDefinitionThatItsBlocksDoNotName(t *testing.T) {
	const changes, notes = 250, 100
	var markdown strings.Builder
	for index := range 3*changes + 1 {
		fmt.Fprintf(&markdown, "A short paragraph %d.\n\n", index)
	}
	for note := range notes {
		fmt.Fprintf(&markdown, "[^f%d]: %s\n\n", note, strings.Repeat("A source of the note. ", 100))
	}
	start, ok := readWhole(t, "the document", parsedDoc(t, markdown.String()))
	if !ok || !start.Layout.reading.Known() {
		t.Fatal("the document does not read back as written")
	}
	readBeside := func(written string) int {
		words := parsedDoc(t, written+"\n\n[^f1]: A source.\n").Children[0].Children
		_, read := readByAnEdit(t, start, []editStep{{change: func(doc *Node) {
			for index := range changes {
				block := *doc.Children[3*index+1]
				block.Children = cloneNode(&Node{Children: words}).Children
				doc.Children[3*index+1] = &block
			}
			doc.Children = append(doc.Children, parsedDoc(t, "Added.\n").Children...)
		}, judged: true}}, ValidDocument{doc: start.Tree}.ReadBacksOf(start))
		if len(read.whole) > 0 {
			t.Fatalf("%q: the edit read whole texts of %v bytes back, want none", written, read.whole)
		}
		return read.bytes()
	}

	plain := readBeside("words")

	for _, written := range []string{"[words](https://a.example/ \"[^x]\")", "words[^f1]"} {
		if bytes, most := readBeside(written), plain+2*changes*(len(written)+len("\n\n[^f1]: x")); bytes > most {
			t.Errorf("%d changes that each write %q read %d bytes back, want at most %d: the same changes without a mark read %d", changes, written, bytes, most, plain)
		}
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (CountReadBacksForTest, CountPartReadsForTest).
func TestAnEditBesideABlockThatJoinsItsNeighbourReadsTheWholeText(t *testing.T) {
	struck := Mark{Type: "strike_through"}
	paragraphOf := func(id string, children ...*Node) *Node {
		return &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(id)}, Children: children}
	}
	document := func(blocks ...*Node) *Node {
		doc := parsedDoc(t, strings.Repeat("A paragraph that no operation names.\n\n", 40))
		EnsureBlockIDs(doc)
		doc.Children = append(blocks, doc.Children...)
		return doc
	}
	judge := func(start *RenderedDocument, after *Node, kept *WrittenReadBack) (string, textRead) {
		var read textRead
		defer CountReadBacksForTest(func(bytes int) { read.whole = append(read.whole, bytes) })()
		defer CountPartReadsForTest(func(bytes int) { read.parts = append(read.parts, bytes) })()
		if err := RefuseMisreadWrite(start.Tree, after, kept); err != nil {
			return fmt.Sprintf("the operation is refused: %v", err), read
		}
		markdown, offsets, layout, err := RenderWithLayout(after)
		if err != nil {
			t.Fatal(err)
		}
		if start.ReadChanges(&RenderedDocument{Tree: after, Markdown: markdown, Offsets: offsets, Layout: layout}, start.RunsTo(after), kept).Known() {
			return "stored after the changed blocks alone: " + markdown, read
		}
		verdict, err := RefuseMisreadStored(start.Tree, start.Markdown, after, markdown, kept)
		return fmt.Sprintf("the edit is refused: %v, %v; stored beside %+v: %s", verdict.Refusal, err, verdict.Excused, markdown), read
	}
	for _, test := range []struct {
		name    string
		joining func() *Node
	}{
		{"a line break behind an empty first paragraph", func() *Node { return paragraphOf("joining", &Node{Type: "text", Text: "\n"}) }},
		{"a text that is struck twice", func() *Node {
			return paragraphOf("joining", &Node{Type: "text", Text: "x", Marks: []Mark{struck, struck}})
		}},
	} {
		first := func() *Node { return paragraphOf("first") }
		words := &Node{Type: "text", Text: "Words."}
		for _, edit := range []struct {
			name          string
			before, after []*Node
		}{
			{"a paragraph behind it", []*Node{first(), test.joining()}, []*Node{first(), test.joining(), paragraphOf("added", words)}},
			{"a paragraph before it", []*Node{first(), test.joining()}, []*Node{first(), paragraphOf("added", words), test.joining()}},
			{"the block itself", []*Node{first(), paragraphOf("joining", words)}, []*Node{first(), test.joining()}},
			{"its words in place of it", []*Node{first(), test.joining()}, []*Node{first(), paragraphOf("joining", words)}},
		} {
			name := test.name + ", " + edit.name
			t.Run(name, func(t *testing.T) {
				before := document(edit.before...)
				start, ok := readWhole(t, name, before)
				if !ok {
					t.Fatal("the document does not render")
				}
				after := &Node{Type: "doc", Attrs: before.Attrs, Children: append(slices.Clone(edit.after), before.Children[len(edit.before):]...)}

				got, read := judge(start, after, ValidDocument{doc: start.Tree}.ReadBacksOf(start))
				want, _ := judge(start, after, &WrittenReadBack{})

				if got != want {
					t.Errorf("the edit that reads its blocks answers\n%s\nwant\n%s", got, want)
				}
				if len(read.whole) == 0 {
					t.Errorf("the edit read no whole text, and the parts %v", read.parts)
				}
			})
		}
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (CountReadBacksForTest, CountPartReadsForTest).
func TestAnEditThatGoesOnReadsNoBlockOnceMore(t *testing.T) {
	added := editStep{change: func(doc *Node) { doc.Children = slices.Insert(doc.Children, 20, parsedDoc(t, "Added.\n").Children...) }, judged: true}
	deleted := editStep{change: func(doc *Node) { doc.Children = slices.Delete(doc.Children, 20, 21) }, judged: true}
	looseItem := editStep{change: func(doc *Node) {
		list := *doc.Children[1]
		first := *list.Children[0]
		first.Children = first.Children[:1]
		list.Children = slices.Replace(slices.Clone(list.Children), 0, 1, &first)
		doc.Children[1] = &list
	}}
	paragraphs := strings.Repeat("A paragraph that no operation names.\n\n", 40)
	for _, test := range []struct {
		name, before string
		first, again []editStep
	}{
		{"one paragraph added and deleted over and over", paragraphs, nil, []editStep{added, deleted}},
		{"paragraphs beside a list that reads back otherwise", "Before.\n\n- One.\n\n  Two.\n- Three.\n- Four.\n\n" + paragraphs, []editStep{looseItem}, []editStep{added}},
	} {
		t.Run(test.name, func(t *testing.T) {
			start, ok := readWhole(t, test.name, parsedDoc(t, test.before))
			if !ok || !start.Layout.reading.Known() {
				t.Fatal("the document does not read back as written")
			}
			partsOf := func(times int) int {
				_, read := readByAnEdit(t, start, slices.Concat(test.first, slices.Repeat(test.again, times)), ValidDocument{doc: start.Tree}.ReadBacksOf(start))
				return len(read.parts)
			}

			once, fiveTimes := partsOf(1), partsOf(5)

			if once == 0 || fiveTimes != once {
				t.Errorf("the edit reads %d blocks' texts where it goes on once and %d where it goes on five times, want one number, and not 0", once, fiveTimes)
			}
		})
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (CountReadBacksForTest, CountPartReadsForTest).
func TestADrawnEditReadsNoMoreTextThanOneThatKnowsNothing(t *testing.T) {
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7430, 5))}
	edits, byBlocks, whole, settled, spared := 0, 0, 0, 0, 0
	for index, source := range joinedCorpora(t, editor.mint) {
		start, ok := readWhole(t, fmt.Sprintf("corpus %d", index), source)
		if !ok || !start.Layout.reading.Known() {
			continue
		}
		for draw := range 4 {
			var steps []editStep
			var made []string
			for before, written := start.Tree, start.Markdown; len(steps) <= draw; {
				edited, kinds := editor.edit(before, 1)
				edited = sharingUnchangedBlocks(before, edited)
				from := slices.Clone(before.Children)
				step := editStep{change: func(doc *Node) {
					made := slices.Clone(edited.Children)
					for at, block := range made {
						if held := slices.Index(from, block); held >= 0 {
							made[at] = doc.Children[held]
						}
					}
					doc.Children = made
				}, settles: editor.random.IntN(3) == 0, judged: editor.random.IntN(4) != 0}
				after := step.after(before, nil)
				if after.Validate() != nil || RefuseMisreadWrite(before, after, nil) != nil {
					break
				}
				text, err := Render(after)
				if err != nil || text == written {
					break
				}
				if step.settles {
					settled++
				}
				steps, made, before, written = append(steps, step), append(made, fmt.Sprintf("%v, settled %t, judged %t", kinds, step.settles, step.judged)), after, text
			}
			if len(steps) == 0 {
				continue
			}
			edits++
			read, unknowing := compareReads(t, fmt.Sprintf("corpus %d, %v", index, made), start, steps)
			if len(read.whole) < len(unknowing.whole) {
				byBlocks++
			}
			if len(read.whole) > 0 {
				whole++
			}
			spared += unknowing.bytes() - read.bytes()
		}
	}
	t.Logf("%d edits with %d settled operations: %d read fewer whole documents, %d read one or more, and they spared %d bytes", edits, settled, byBlocks, whole, spared)
	if edits < 400 || settled < 100 || byBlocks*3 < edits || whole*20 < edits {
		t.Errorf("%d edits with %d settled operations, %d of which read fewer whole documents and %d one or more; want 400, 100, a third and a twentieth", edits, settled, byBlocks, whole)
	}
}
