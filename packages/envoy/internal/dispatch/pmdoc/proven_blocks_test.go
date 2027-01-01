package pmdoc

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// readsBlocksOfAnyLengthOf is ReadBacksOf without its bound of half a document, which a short
// document meets with its first change.
func readsBlocksOfAnyLengthOf(start *Node, rendered *RenderedDocument) *WrittenReadBack {
	kept := ReadBacksOf(start, func() *RenderedDocument { return rendered })
	kept.proven.begin()
	kept.proven.most = math.MaxInt
	return kept
}

func sharingUnchangedBlocks(before, after *Node) *Node {
	held := map[string]*Node{}
	for _, block := range before.Children {
		held[block.ID()] = block
	}
	shared := &Node{Type: after.Type, Attrs: after.Attrs, Children: slices.Clone(after.Children)}
	for index, block := range shared.Children {
		if same := held[block.ID()]; same != nil && same.EqualWithBlockIDs(block) {
			shared.Children[index] = same
		}
	}
	return shared
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestTheChangedBlocksAnswerForTheOperationsOfAnEdit(t *testing.T) {
	logtest.SetDefault(t, &logtest.Recorder{})
	editor := &blockEditor{t: t, random: rand.New(rand.NewPCG(7430, 1))}
	taken, refused, byBlocks := 0, 0, 0
	for index, before := range joinedCorpora(t, editor.mint) {
		start, rendered := readWhole(t, fmt.Sprintf("corpus %d", index), before)
		if !rendered || !start.Layout.reading.Known() {
			continue
		}
		kept := readsBlocksOfAnyLengthOf(before, start)
		for step := range 5 {
			edited, kinds := editor.edit(before, 1+editor.random.IntN(2))
			after := sharingUnchangedBlocks(before, edited)
			if after.Validate() != nil {
				break
			}
			kept.Tree = nil
			got, want := RefuseMisreadWrite(before, after, kept), RefuseMisreadWrite(before, after, nil)
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("corpus %d, step %d, %v: the changed blocks answer %v, the whole document %v", index, step, kinds, got, want)
			}
			if want != nil {
				refused++
				continue
			}
			taken++
			if kept.Tree == nil {
				byBlocks++
			}
			before = after
		}
	}
	t.Logf("%d operations taken, %d of them by their changed blocks, and %d refused", taken, byBlocks, refused)
	if taken < 500 || 3*byBlocks < taken || refused < 10 {
		t.Errorf("%d operations were taken, %d of them by their changed blocks, and %d refused; want at least 500, a third of them, and 10", taken, byBlocks, refused)
	}
}

func TestWhichBlocksAnOperationReadsBack(t *testing.T) {
	t.Parallel()
	const lists = "- a\n\n* b\n\n- c\n\n1. d\n\n- e\n\n"
	var text strings.Builder
	for index := range 100 {
		fmt.Fprintf(&text, "Paragraph %d.\n\n", index)
	}
	paragraphs := text.String()
	add := func(at int, markdown string) func(*testing.T, *Node) {
		return func(t *testing.T, doc *Node) {
			doc.Children = slices.Insert(doc.Children, at, parsedDoc(t, markdown).Children...)
		}
	}
	empty := func(at int) func(*testing.T, *Node) {
		return func(_ *testing.T, doc *Node) {
			doc.Children = slices.Insert(doc.Children, at, &Node{Type: "paragraph"})
		}
	}
	remove := func(at int) func(*testing.T, *Node) {
		return func(_ *testing.T, doc *Node) { doc.Children = slices.Delete(doc.Children, at, at+1) }
	}
	for _, test := range []struct {
		name, before string
		operations   []func(*testing.T, *Node)
		want         []blockSpan
	}{
		{"nothing", paragraphs, nil, nil},
		{"an added paragraph", paragraphs, []func(*testing.T, *Node){add(7, "Added.\n")}, []blockSpan{{6, 9}}},
		{"a paragraph added first", paragraphs, []func(*testing.T, *Node){add(0, "Added.\n")}, []blockSpan{{0, 2}}},
		{"a paragraph added last", paragraphs, []func(*testing.T, *Node){add(100, "Added.\n")}, []blockSpan{{99, 101}}},
		{"a deleted paragraph", paragraphs, []func(*testing.T, *Node){remove(7)}, []blockSpan{{6, 8}}},
		{"a paragraph added beside an empty one", paragraphs, []func(*testing.T, *Node){empty(7), add(8, "Added.\n")}, []blockSpan{{6, 10}}},
		{"two paragraphs added apart", paragraphs, []func(*testing.T, *Node){add(20, "Added.\n"), add(3, "Added.\n")}, []blockSpan{{2, 5}, {20, 23}}},
		{"more blocks than the search for a kept one reaches over", paragraphs, []func(*testing.T, *Node){add(7, paragraphs)}, []blockSpan{{6, 108}}},
		{"a list added after a list, before a paragraph", "- a\n\n" + paragraphs, []func(*testing.T, *Node){add(1, "- b\n")}, []blockSpan{{0, 3}}},
		{"a list added before lists of its kind, whose markers it turns", lists + paragraphs, []func(*testing.T, *Node){add(0, "- z\n")}, []blockSpan{{0, 4}}},
		{"a numbered list added before a numbered one", lists + paragraphs, []func(*testing.T, *Node){add(3, "1. z\n")}, []blockSpan{{2, 5}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc := parsedDoc(t, test.before)
			start, rendered := readWhole(t, test.name, doc)
			if !rendered || !start.Layout.reading.Known() {
				t.Fatalf("the document %q does not read back as written", test.before)
			}
			after := &Node{Type: doc.Type, Attrs: doc.Attrs, Children: slices.Clone(doc.Children)}
			for _, operation := range test.operations {
				operation(t, after)
			}

			if got := readingWindows(changedStretches(doc.Children, after.Children), after.Children); !slices.Equal(got, test.want) {
				t.Errorf("the operation reads the blocks %v, want %v", got, test.want)
			}
			if !readsBlocksOfAnyLengthOf(doc, start).proven.prove(after) {
				t.Error("the changed blocks do not decide")
			}
		})
	}
}

func TestAnEditOfHalfADocumentKeepsItsReadingOfTheWhole(t *testing.T) {
	t.Parallel()
	row := func(number int) string {
		return fmt.Sprintf("| Entry %d | %s |\n", number, strings.Repeat("words ", 20))
	}
	table := func(rows int) string {
		var text strings.Builder
		text.WriteString("| Entry | Notes |\n| --- | --- |\n")
		for number := range rows {
			text.WriteString(row(number))
		}
		return text.String() + "\n"
	}
	addRow := func(t *testing.T, doc *Node, at int) {
		edited := *doc.Children[at]
		edited.Children = append(slices.Clone(edited.Children), parsedDoc(t, table(1)).Children[0].Children[1])
		doc.Children[at] = &edited
	}
	paragraphs := strings.Repeat("A paragraph that no operation names.\n\n", 2_000)
	container := ":::plan_task{#t1}\n" + strings.Repeat("A child that no operation names.\n\n", 399) + "The last child.\n:::\n\n"
	for _, test := range []struct {
		name, before string
		edit         func(*testing.T, *Node)
		whole        bool
	}{
		{"a row added to a table that is most of the document", "Before.\n\n" + table(400) + "After.\n", func(t *testing.T, doc *Node) { addRow(t, doc, 1) }, false},
		{"a paragraph added beside that table", "Before.\n\n" + table(400) + "After.\n", func(t *testing.T, doc *Node) {
			doc.Children = append(doc.Children[:2:2], parsedDoc(t, "Added.\n").Children[0], doc.Children[2])
		}, false},
		{"a child added to a container that is most of the document", "Before.\n\n" + container + "After.\n", func(t *testing.T, doc *Node) {
			edited := *doc.Children[1]
			edited.Children = slices.Insert(slices.Clone(edited.Children), 200, parsedDoc(t, "Added.\n").Children[0])
			doc.Children[1] = &edited
		}, false},
		{"another table in the place of that table", "Before.\n\n" + table(400) + "After.\n", func(t *testing.T, doc *Node) {
			doc.Children[1] = parsedDoc(t, table(300)).Children[0]
		}, true},
		{"a row added to a small table of a long document", paragraphs + table(5), func(t *testing.T, doc *Node) { addRow(t, doc, len(doc.Children)-1) }, false},
		{"a row added to the table of a short document", "Before.\n\n" + table(1), func(t *testing.T, doc *Node) { addRow(t, doc, 1) }, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			before := parsedDoc(t, test.before)
			start, rendered := readWhole(t, test.name, before)
			if !rendered || !start.Layout.reading.Known() {
				t.Fatal("the document does not read back as written")
			}
			after := &Node{Type: before.Type, Attrs: before.Attrs, Children: slices.Clone(before.Children)}
			test.edit(t, after)
			kept := ReadBacksOf(before, func() *RenderedDocument { return start })

			if err := RefuseMisreadWrite(before, after, kept); err != nil {
				t.Fatal(err)
			}

			if whole := kept.Tree != nil; whole != test.whole {
				t.Errorf("the whole document was read and kept: %t, want %t", whole, test.whole)
			}
		})
	}
}
