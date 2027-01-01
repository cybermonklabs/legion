package pmdoc

import (
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

var footnotedLabels = []string{"one", "Two", "3", "x-y"}

func footnotedMarkdown(random *rand.Rand) string {
	const blocks = 30
	var text strings.Builder
	label := func() string { return footnotedLabels[random.IntN(len(footnotedLabels))] }
	defined := 0
	for index := range blocks {
		if left := len(footnotedLabels) - defined; random.IntN(blocks-index) < left {
			fmt.Fprintf(&text, "[^%s]: The note %d stands here", footnotedLabels[defined], index)
			if random.IntN(2) == 0 {
				fmt.Fprintf(&text, ", and it names another[^%s].\n\n    Its second paragraph", label())
			}
			text.WriteString(".\n\n")
			defined++
			continue
		}
		switch random.IntN(7) {
		case 0:
			fmt.Fprintf(&text, "Paragraph %d refers to a note[^%s], and *it says[^%s]* so twice.\n\n", index, label(), strings.ToUpper(label()))
		case 1:
			fmt.Fprintf(&text, "- item %d[^%s]\n- the item after it\n\n", index, label())
		case 2:
			fmt.Fprintf(&text, "Paragraph %d holds \\[^%s] as text, and [^other] refers to nothing.\n\n", index, label())
		case 3:
			fmt.Fprintf(&text, "| Row %d | Note |\n| --- | --- |\n| first | [^%s] |\n| second | none |\n\n", index, label())
		case 4:
			fmt.Fprintf(&text, ":::callout{kind=\"note\" title=\"Block %d\"}\nIt refers to a note[^%s].\n:::\n\n", index, label())
		default:
			fmt.Fprintf(&text, "Paragraph %d refers to no note, and no other block needs it.\n\n", index)
		}
	}
	return text.String()
}

func editFootnotes(editor *blockEditor, before *Node) (*Node, string) {
	if editor.random.IntN(2) == 0 {
		after, kinds := editor.edit(before, 1+editor.random.IntN(2))
		return after, strings.Join(kinds, ", ")
	}
	after := cloneNode(before)
	var texts, references []*Node
	Walk(after, func(node *Node) bool {
		switch node.Type {
		case "text":
			texts = append(texts, node)
		case "footnote_reference":
			references = append(references, node)
		}
		return true
	})
	label := footnotedLabels[editor.random.IntN(len(footnotedLabels))]
	if len(references) > 0 && editor.random.IntN(2) == 0 {
		references[editor.random.IntN(len(references))].Attrs.Core = FootnoteAttrs{Label: Some(label)}
		return after, "another reference"
	}
	texts[editor.random.IntN(len(texts))].Text += " [^" + label + "] as text"
	return after, "a label as text"
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestTheChangedBlocksAnswerForADocumentWithFootnotes(t *testing.T) {
	logtest.SetDefault(t, &logtest.Recorder{})
	refused, taken, operations, whole, known := 0, 0, 0, 0, 0
	for seed := range uint64(250) {
		random := rand.New(rand.NewPCG(7430, seed))
		editor := &blockEditor{t: t, random: random}
		doc, err := ParseWithBlockIDs(footnotedMarkdown(random), editor.mint)
		if err != nil {
			t.Fatal(err)
		}
		before, ok := readWhole(t, fmt.Sprintf("seed %d", seed), doc)
		if !ok || !before.Layout.reading.Known() {
			t.Fatalf("seed %d: the document does not read back as written", seed)
		}
		for step := range 6 {
			edited, kinds := editFootnotes(editor, before.Tree)
			after := sharingUnchangedBlocks(before.Tree, edited)
			if after.Validate() != nil {
				continue
			}
			name := fmt.Sprintf("seed %d, step %d, %s", seed, step, kinds)
			kept := readsBlocksOfAnyLengthOf(before.Tree, before)
			got, want := RefuseMisreadWrite(before.Tree, after, kept), RefuseMisreadWrite(before.Tree, after, nil)
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Errorf("%s: the changed blocks answer %v for the operation, the whole document %v", name, got, want)
			}
			next, rendered := readWhole(t, name, after)
			if rendered {
				if reading := before.ReadChanges(next, before.RunsTo(after), nil); reading.Known() {
					known++
					if reading != next.Layout.reading {
						t.Errorf("%s: the changed blocks say %+v of the document, the whole document %+v", name, reading, next.Layout.reading)
					}
				}
			}
			if want != nil {
				refused++
				continue
			}
			taken++
			if kept.Tree == nil {
				operations++
			}
			if !rendered || !next.Layout.reading.Known() {
				continue
			}
			whole++
			before = next
		}
	}
	t.Logf("%d operations taken, %d of them by their changed blocks, and %d refused; %d documents read back as written, %d of them by their changed blocks", taken, operations, refused, whole, known)
	if taken < 500 || 2*operations < taken || 2*known < whole || refused < 10 {
		t.Error("too few operations, refusals or answers by the changed blocks to compare")
	}
}

func TestAPartReadsItsReferencesAsTheDocumentDoes(t *testing.T) {
	t.Parallel()
	labels := []string{"a", "b-c"}
	text := "See[^a] and [^B-C], not [^d].\n"
	back, _, err := readPart(WithStandInDefinitions(text, labels), false, labels)
	if err != nil {
		t.Fatal(err)
	}
	doc := parsedDoc(t, text+"\n[^a]: There.\n\n[^b-c]: Here.\n")
	if want := doc.Children[:1]; !slices.EqualFunc(back.Children, want, (*Node).Equal) {
		t.Errorf("the part reads back as %d blocks, %q; want the document's first block alone", len(back.Children), TextContent(back))
	}
	if _, _, err := readPart("```\nAn open fence.\n\n[^a]: x", false, []string{"a"}); err == nil {
		t.Error("a part whose open block takes the definition into it reads back")
	}
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestManyChangesBesideManyFootnotesHoldNoDefinitionOnceForEachChange(t *testing.T) {
	allocated := func(claims int) uint64 {
		var markdown strings.Builder
		for index := range claims {
			fmt.Fprintf(&markdown, "Claim %d stands.[^%d]\n\nKept %d.\n\nKept beside it %d.\n\n", index, index, index, index)
		}
		for index := range 2 * claims {
			fmt.Fprintf(&markdown, "[^%d]: Source %d.\n\n", index, index)
		}
		doc := parsedDoc(t, markdown.String())
		before, rendered := readWhole(t, "before the edit", doc)
		if !rendered || !before.Layout.reading.Known() {
			t.Fatal("the document does not read back as written")
		}
		edited := cloneNode(doc)
		for index := range claims {
			edited.Children[3*index].Children[0].Text = fmt.Sprintf("Claim %d holds.", index)
		}
		after, rendered := readWhole(t, "after the edit", edited)
		if !rendered {
			t.Fatal("the edited document has no rendering")
		}
		runs := before.RunsTo(edited)
		var start, end runtime.MemStats
		runtime.ReadMemStats(&start)
		reading := before.ReadChanges(after, runs, nil)
		runtime.ReadMemStats(&end)
		if reading.Known() {
			t.Fatal("the changed blocks answer, want a read of the whole text where their definitions are longer than it")
		}
		return end.TotalAlloc - start.TotalAlloc
	}
	if once, twice := allocated(300), allocated(600); twice > 3*once {
		t.Errorf("an edit of 300 claims beside 600 footnotes allocates %d bytes, and one of twice as many %d, want at most three times as much", once, twice)
	}
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestAnOperationBesideManyFootnotesHoldsNoDefinitionOnceForEachChange(t *testing.T) {
	const changes = 300
	label := func(index int) string { return fmt.Sprintf("%d%s", index, strings.Repeat("a", 200)) }
	var markdown strings.Builder
	for index := range 3*changes + 1 {
		fmt.Fprintf(&markdown, "Kept %d.\n\n", index)
	}
	markdown.WriteString(strings.Repeat("A paragraph that no operation names.\n\n", 3000))
	for index := range changes {
		fmt.Fprintf(&markdown, "[^%s]: Source.\n\n", label(index))
	}
	start, rendered := readWhole(t, "the document", parsedDoc(t, markdown.String()))
	if !rendered || !start.Layout.reading.Known() {
		t.Fatal("the document does not read back as written")
	}
	inserted := func(doc *Node, kept *WrittenReadBack, markdown string) *Node {
		out := *doc
		out.Children = slices.Insert(slices.Clone(doc.Children), 1, parsedDoc(t, markdown).Children...)
		if err := RefuseMisreadWrite(doc, &out, kept); err != nil {
			t.Fatal(err)
		}
		return &out
	}
	for _, test := range []struct{ name, first, changed string }{
		{"links whose title holds the mark of one", "", "[Go](https://a.example/ \"[^x]\")"},
		{"references in paragraphs that one operation inserted", strings.Repeat("Added.\n\n", 3*changes), "See[^" + label(0) + "]"},
	} {
		changed := parsedDoc(t, test.changed+"\n\n[^"+label(0)+"]: Source.\n").Children[0]
		allocated := func(count int) uint64 {
			doc, kept := start.Tree, ReadBacksOf(start.Tree, start)
			if test.first != "" {
				doc = inserted(doc, kept, test.first)
			}
			edited := *doc
			edited.Children = slices.Clone(doc.Children)
			for index := range count {
				block := *doc.Children[3*index+1]
				block.Children = cloneNode(changed).Children
				edited.Children[3*index+1] = &block
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			inserted(&edited, kept, "Added last.\n")
			runtime.ReadMemStats(&after)
			return after.TotalAlloc - before.TotalAlloc
		}
		if half, all := allocated(changes/2), allocated(changes); all > half+half/2 {
			t.Errorf("%s: an operation after %d changes allocates %d bytes, and one after %d %d, want at most half as much again", test.name, changes/2, half, changes, all)
		}
	}
}
