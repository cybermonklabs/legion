package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func readWhole(t *testing.T, name string, doc *Node) (*RenderedDocument, bool) {
	t.Helper()
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		return nil, false
	}
	verdict, err := RefuseMisreadStored(nil, "", doc, markdown, nil)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if verdict.Reading.Known() && verdict.Reading.Size(markdown) != MeasureDocument(markdown) {
		t.Errorf("%s: the read-back counts %+v, MeasureDocument %+v", name, verdict.Reading.Size(markdown), MeasureDocument(markdown))
	}
	return &RenderedDocument{Tree: doc, Markdown: markdown, Offsets: offsets, Layout: layout.WithReading(verdict.Reading), Schema: ServedSchema()}, true
}

func joinedCorpora(t *testing.T, mint func() string) []*Node {
	t.Helper()
	var docs []*Node
	for _, corpus := range corpusMarkdown(t) {
		doc, err := Parse(corpus.markdown)
		if err != nil || len(FootnoteDefinitionLabels(doc)) > 0 {
			continue
		}
		docs = append(docs, doc)
	}
	joined := make([]*Node, 0, len(docs))
	for index := range docs {
		doc := cloneNode(docs[index])
		for _, beside := range []int{1, 2} {
			for _, block := range cloneNode(docs[(index+beside)%len(docs)]).Children {
				if block.Type != "frontmatter" {
					doc.Children = append(doc.Children, block)
				}
			}
		}
		for _, block := range doc.Children {
			block.Attrs.BlockID = Some(mint())
		}
		joined = append(joined, doc)
	}
	return joined
}

func TestTheChangedBlocksReadAsTheWholeDocumentDoes(t *testing.T) {
	t.Parallel()
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7430, 31))}
	edits, whole, known := 0, 0, 0
	for index, source := range joinedCorpora(t, editor.mint) {
		before, ok := readWhole(t, fmt.Sprintf("corpus %d", index), source)
		for step := 0; ok && step < 4 && before.Layout.reading.Known(); step++ {
			tree, kinds := editor.edit(before.Tree, 1+editor.random.IntN(3))
			name := fmt.Sprintf("corpus %d, step %d, %v", index, step, kinds)
			after, rendered := readWhole(t, name, tree)
			if !rendered {
				break
			}
			edits++
			got, want := before.ReadChanges(after, before.RunsTo(after.Tree), nil), after.Layout.reading
			if want.Known() {
				whole++
			}
			if got.Known() {
				known++
				if got != want {
					t.Errorf("%s: the changed blocks count %+v and read back as written; the whole document counts %+v", name, got.counts, want.counts)
				}
			}
			before = after
		}
	}
	t.Logf("%d edits: %d documents read back as written, %d of them by their changed blocks", edits, whole, known)
	if edits < 500 || 3*known < whole {
		t.Errorf("%d edits left %d documents that read back as written, and the changed blocks said so of %d; want at least 500 edits and a third of the documents", edits, whole, known)
	}
}

func TestWhichBlocksAnEditReadsBack(t *testing.T) {
	t.Parallel()
	paragraphs := func(count int) string {
		var text strings.Builder
		for index := range count {
			fmt.Fprintf(&text, "Paragraph %d stands in the document, and no edit of these rows changes it.\n\n", index)
		}
		return text.String()
	}
	table := func(rows int) string {
		var text strings.Builder
		text.WriteString("| Entry | Notes |\n| --- | --- |\n")
		for number := range rows {
			fmt.Fprintf(&text, "| Entry %d | This row stands in the table. |\n", number)
		}
		return text.String()
	}
	rowOf := func(at, row int) func(*Node) {
		return func(doc *Node) {
			doc.Children[at].Children[row].Children[1].Children[0].Children[0].Text = "This row is another one now."
		}
	}
	container := func(children int) string {
		return ":::plan_task{#t1}\n" + strings.TrimSuffix(paragraphs(children), "\n\n") + "\n:::\n"
	}
	childOf := func(at, child int) func(*Node) {
		return func(doc *Node) { doc.Children[at].Children[child].Children[0].Text = "This child is another one now." }
	}
	everyRowOf := func(at, rows int) []func(*Node) {
		var edits []func(*Node)
		for row := range rows {
			edits = append(edits, rowOf(at, row+1))
		}
		return edits
	}
	word := func(at int) func(*Node) {
		return func(doc *Node) {
			doc.Children[at] = &Node{Type: "paragraph", Attrs: doc.Children[at].Attrs, Children: []*Node{{Type: "text", Text: "Changed."}}}
		}
	}
	empty := func(at int) func(*Node) {
		return func(doc *Node) {
			doc.Children = slices.Insert(doc.Children, at, &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(fmt.Sprintf("empty-%d", len(doc.Children)))}})
		}
	}
	add := func(at int, markdown string) func(*Node) {
		return func(doc *Node) {
			added := parsedDoc(t, markdown).Children
			for index, block := range added {
				block.Attrs.BlockID = Some(fmt.Sprintf("added-%d-%d", len(doc.Children), index))
			}
			doc.Children = slices.Insert(doc.Children, at, added...)
		}
	}
	all := func(edits ...func(*Node)) func(*Node) {
		return func(doc *Node) {
			for _, edit := range edits {
				edit(doc)
			}
		}
	}
	remove := func(at int) func(*Node) {
		return func(doc *Node) { doc.Children = slices.Delete(doc.Children, at, at+1) }
	}
	const lists = "- a\n\n* b\n\n- c\n\n"
	for _, test := range []struct {
		name, before  string
		prepare, edit func(*Node)
		want          []blockSpan
	}{
		{"a changed paragraph", paragraphs(20), nil, word(7), []blockSpan{{6, 9}}},
		{"the first paragraph", paragraphs(20), nil, word(0), []blockSpan{{0, 2}}},
		{"the last paragraph", paragraphs(20), nil, word(19), []blockSpan{{18, 20}}},
		{"an added paragraph", paragraphs(20), nil, add(7, "Added.\n"), []blockSpan{{6, 9}}},
		{"a paragraph added first", paragraphs(20), nil, add(0, "Added.\n"), []blockSpan{{0, 2}}},
		{"a paragraph added last", paragraphs(20), nil, add(20, "Added.\n"), []blockSpan{{19, 21}}},
		{"more added blocks than the search for a kept one reaches over", paragraphs(20), nil, add(7, paragraphs(100)), []blockSpan{{6, 108}}},
		{"two paragraphs apart", paragraphs(20), nil, all(word(3), word(9)), []blockSpan{{2, 5}, {8, 11}}},
		{"two paragraphs with one between them", paragraphs(20), nil, all(word(3), word(5)), []blockSpan{{2, 7}}},
		{"two paragraphs with two between them", paragraphs(20), nil, all(word(3), word(6)), []blockSpan{{2, 5}, {5, 8}}},
		{"a deleted paragraph", paragraphs(20), nil, remove(7), []blockSpan{{6, 8}}},
		{"a paragraph added beside an empty one", paragraphs(20), empty(7), add(8, "Added.\n"), []blockSpan{{6, 10}}},
		{"a paragraph between empty ones", paragraphs(20), all(empty(7), empty(9)), word(8), []blockSpan{{6, 11}}},
		{"two paragraphs with only empty ones between them", paragraphs(20), all(empty(7), empty(7)), all(word(6), word(9)), []blockSpan{{5, 11}}},
		{"front matter", "---\ntitle: a\n---\n\n" + paragraphs(20), nil, word(8), []blockSpan{{7, 10}}},
		{"a paragraph added before a first one that opens with a byte order mark", "&#xFEFF;First.\n\n" + paragraphs(20), nil, add(0, "Added.\n"), nil},
		{"a list added after a list, before a paragraph", "- a\n\n" + paragraphs(20), nil, add(1, "- z\n"), []blockSpan{{0, 3}}},
		{"a list whose marker turns with the list before it", "- a\n\n* b\n\n" + paragraphs(20), nil, remove(0), nil},
		{"a list added before three lists of its kind", paragraphs(1) + lists + paragraphs(20), nil, add(1, "- z\n"), nil},
		{"a list of another kind added before three lists", paragraphs(1) + lists + paragraphs(20), nil, add(1, "1. z\n"), []blockSpan{{0, 3}}},
		{"a list deleted and another added in its place before two lists of their kind", paragraphs(1) + lists + paragraphs(20), nil, all(remove(1), add(1, "- z\n")), []blockSpan{{0, 3}}},
		{"a paragraph added between two lists of one kind", "- a\n\n* b\n\n" + paragraphs(20), nil, add(1, "Added.\n"), nil},
		{"a paragraph deleted between two lists of one kind", "- a\n\nBetween.\n\n- b\n\n" + paragraphs(20), nil, remove(1), nil},
		{"a paragraph moved behind the list after it, whose marker it turns", "- a\n\nBetween.\n\n- b\n\n" + paragraphs(20), nil, func(doc *Node) {
			doc.Children[1], doc.Children[2] = doc.Children[2], doc.Children[1]
		}, nil},
		{"a numbered list added between lists of both kinds", lists + "1. d\n\n- e\n\n" + paragraphs(20), nil, add(3, "1. z\n"), nil},
		{"a rule first", "***\n\n" + paragraphs(20), nil, word(8), nil},
		{"a paragraph of a document with a footnote", paragraphs(20) + "See[^1].\n\n[^1]: There.\n", nil, word(7), []blockSpan{{6, 9}}},
		{"the last paragraph before a reference", paragraphs(20) + "See[^1].\n\n[^1]: There.\n", nil, word(19), []blockSpan{{18, 21}}},
		{"a reference that goes", paragraphs(20) + "See[^1].\n\n[^1]: There.\n", nil, word(20), []blockSpan{{19, 22}}},
		{"a definition that goes", paragraphs(20) + "See.\n\n[^1]: There.\n", nil, remove(21), nil},
		{"two labels that read as one", paragraphs(20) + "See[^a].\n\n[^a]: There.\n\n[^A]: Here.\n", nil, word(7), nil},
		{"most of the document", paragraphs(5), nil, word(2), nil},
		{"a paragraph beside a table that is most of the document", "Before.\n\n" + table(400) + "\nAfter.\n", nil, word(2), []blockSpan{{1, 3}}},
		{"a row of a table that is most of the document", "Before.\n\n" + table(400) + "\nAfter.\n", nil, rowOf(1, 7), []blockSpan{{0, 3}}},
		{"a child of a container that is most of the document", "Before.\n\n" + container(400) + "\nAfter.\n", nil, childOf(1, 7), []blockSpan{{0, 3}}},
		{"a paragraph beside that container", "Before.\n\n" + container(400) + "\nAfter.\n", nil, word(2), []blockSpan{{1, 3}}},
		{"two far children of that container", "Before.\n\n" + container(400) + "\nAfter.\n", nil, all(childOf(1, 7), childOf(1, 390)), []blockSpan{{0, 3}}},
		{"every third child of that container", "Before.\n\n" + container(400) + "\nAfter.\n", nil, func(doc *Node) {
			for child := 1; child < 400; child += 3 {
				childOf(1, child)(doc)
			}
		}, nil},
		{"every row of a table that is most of the document", "Before.\n\n" + table(20) + "\nAfter.\n", nil, all(everyRowOf(1, 20)...), nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc := parsedDoc(t, test.before)
			EnsureBlockIDs(doc)
			for index, block := range doc.Children {
				block.Attrs.BlockID = Some(fmt.Sprintf("block-%d", index))
			}
			if test.prepare != nil {
				test.prepare(doc)
			}
			before, ok := readWhole(t, test.name, doc)
			if !ok || !before.Layout.reading.Known() {
				t.Fatalf("the document %q does not read back as written", test.before)
			}
			edited := cloneNode(doc)
			test.edit(edited)
			after, ok := readWhole(t, test.name, edited)
			if !ok || !after.Layout.reading.Known() {
				t.Fatalf("the edited document does not read back as written")
			}
			runs := before.RunsTo(edited)
			operated := sharingUnchangedBlocks(doc, edited)

			reading := before.ReadChanges(after, runs, nil)
			byOperation := ReadBacksOf(doc, before).proven.prove(operated)

			if reading.Known() != (test.want != nil) || byOperation != (test.want != nil) {
				t.Fatalf("the changed blocks decide for the edit: %v, and for its operation: %v; want %v", reading.Known(), byOperation, test.want != nil)
			}
			if test.want == nil {
				return
			}
			nextOf := func(windows []changedWindow) []blockSpan {
				spans := make([]blockSpan, 0, len(windows))
				for _, window := range windows {
					spans = append(spans, window.next)
				}
				return spans
			}
			windows, _ := changedWindows(runs, laidOutOf(before), laidOutOf(after))
			if got := nextOf(windows); !slices.Equal(got, test.want) {
				t.Errorf("the edit reads back the blocks %v, want %v", got, test.want)
			}
			windows, _ = changedFrom(doc.Children, operated.Children)
			if got := nextOf(windows); !slices.Equal(got, test.want) {
				t.Errorf("its operation reads back the blocks %v, want %v", got, test.want)
			}
			if reading != after.Layout.reading {
				t.Errorf("the changed blocks count %+v, the whole document %+v", reading.counts, after.Layout.reading.counts)
			}
		})
	}
}

func TestARowThatIsNotReadHasTheLineItHadBefore(t *testing.T) {
	t.Parallel()
	doc := parsedDoc(t, "Before.\n\n| Entry | Notes |\n| --- | --- |\n| one | kept |\n| two | kept |\n| three | kept |\n| four | kept |\n\nAfter.\n\n"+strings.Repeat("A paragraph that no edit changes.\n\n", 10))
	before, ok := readWhole(t, "before the edit", doc)
	if !ok || !before.Layout.reading.Known() {
		t.Fatal("the document does not read back as written")
	}
	edited := cloneNode(doc)
	edited.Children[1].Children[4].Children[1].Children[0].Children[0].Text = "changed"
	after, ok := readWhole(t, "after the edit", edited)
	if !ok {
		t.Fatal("the edited document has no rendering")
	}
	for name, test := range map[string]struct {
		markdown string
		known    bool
	}{
		"as written":             {after.Markdown, true},
		"another word in a row":  {strings.Replace(after.Markdown, "two | kept", "two | lost", 1), false},
		"another delimiter line": {strings.Replace(after.Markdown, "| --- | --- |", "| --- | :-- |", 1), false},
	} {
		as := *after
		as.Markdown = test.markdown
		if got := before.ReadChanges(&as, before.RunsTo(edited), nil); got.Known() != test.known {
			t.Errorf("%s: the changed rows answer for the text: %t, want %t", name, got.Known(), test.known)
		}
	}
}
