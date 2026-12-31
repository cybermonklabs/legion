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
		for trial := range 6 {
			name := fmt.Sprintf("corpus %d, trial %d", index, trial)
			before, ok := readWhole(t, name, cloneNode(source))
			for step := 0; ok && step < 4 && before.Layout.reading.Known(); step++ {
				tree, kinds := editor.edit(before.Tree, 1+editor.random.IntN(3))
				name := fmt.Sprintf("%s, step %d, %v", name, step, kinds)
				after, rendered := readWhole(t, name, tree)
				if !rendered {
					break
				}
				edits++
				got, want := before.ReadChanges(after.Tree, after.Markdown, after.Layout, before.RunsTo(after.Tree)), after.Layout.reading
				if want.Known() {
					whole++
				}
				if got.Known() {
					known++
					if !want.Known() || *got.counts != *want.counts {
						t.Errorf("%s: the changed blocks count %+v and read back as written; the whole document counts %+v", name, got.counts, want.counts)
					}
				}
				before = after
			}
		}
	}
	t.Logf("%d edits: %d documents read back as written, %d of them by their changed blocks", edits, whole, known)
	if edits < 500 || 2*known < whole {
		t.Errorf("%d edits left %d documents that read back as written, and the changed blocks said so of %d; want at least 500 edits and half of the documents", edits, whole, known)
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
	word := func(at int) func(*Node) {
		return func(doc *Node) {
			doc.Children[at] = &Node{Type: "paragraph", Attrs: doc.Children[at].Attrs, Children: []*Node{{Type: "text", Text: "Changed."}}}
		}
	}
	empty := func(at int) func(*Node) {
		return func(doc *Node) {
			doc.Children = slices.Insert(doc.Children, at, &Node{Type: "paragraph", Attrs: Attrs{BlockID: Some(fmt.Sprintf("empty-%d", at))}})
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
	for _, test := range []struct {
		name, before  string
		prepare, edit func(*Node)
		want          []blockSpan
	}{
		{"a changed paragraph", paragraphs(20), nil, word(7), []blockSpan{{6, 9}}},
		{"the first paragraph", paragraphs(20), nil, word(0), []blockSpan{{0, 2}}},
		{"the last paragraph", paragraphs(20), nil, word(19), []blockSpan{{18, 20}}},
		{"two paragraphs apart", paragraphs(20), nil, all(word(3), word(9)), []blockSpan{{2, 5}, {8, 11}}},
		{"two paragraphs with one between them", paragraphs(20), nil, all(word(3), word(5)), []blockSpan{{2, 7}}},
		{"two paragraphs with two between them", paragraphs(20), nil, all(word(3), word(6)), []blockSpan{{2, 5}, {5, 8}}},
		{"a deleted paragraph", paragraphs(20), nil, remove(7), []blockSpan{{6, 8}}},
		{"a paragraph between empty ones", paragraphs(20), all(empty(7), empty(9)), word(8), []blockSpan{{6, 11}}},
		{"two paragraphs with only empty ones between them", paragraphs(20), all(empty(7), empty(7)), all(word(6), word(9)), []blockSpan{{5, 11}}},
		{"front matter", "---\ntitle: a\n---\n\n" + paragraphs(20), nil, word(8), []blockSpan{{7, 10}}},
		{"a list whose marker changes with the list before it", "- a\n\n* b\n\n" + paragraphs(20), nil, remove(0), nil},
		{"a rule first", "***\n\n" + paragraphs(20), nil, word(8), nil},
		{"a footnote definition", paragraphs(20) + "See[^1].\n\n[^1]: There.\n", nil, word(7), nil},
		{"most of the document", paragraphs(5), nil, word(2), nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc := parsedDoc(t, test.before)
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
			from, to := laidOut{before.Tree, before.Markdown, before.Layout}, laidOut{after.Tree, after.Markdown, after.Layout}

			reading := before.ReadChanges(edited, after.Markdown, after.Layout, runs)

			if reading.Known() != (test.want != nil) {
				t.Fatalf("the changed blocks decide: %v, want %v", reading.Known(), test.want != nil)
			}
			if test.want == nil {
				return
			}
			windows, _ := changedWindows(runs, from, to)
			var got []blockSpan
			for _, window := range windows {
				got = append(got, window.next)
			}
			if !slices.Equal(got, test.want) {
				t.Errorf("the edit reads back the blocks %v, want %v", got, test.want)
			}
			if *reading.counts != *after.Layout.reading.counts {
				t.Errorf("the changed blocks count %+v, the whole document %+v", *reading.counts, *after.Layout.reading.counts)
			}
		})
	}
}
