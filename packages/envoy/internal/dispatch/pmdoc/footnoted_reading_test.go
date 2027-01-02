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

var footnotedLabels = []string{"one", "Two", "3", "x-y", `a\[b`}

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
	label := strings.ReplaceAll(footnotedLabels[editor.random.IntN(len(footnotedLabels))], `\`, "")
	text := texts[editor.random.IntN(len(texts))]
	change := editor.random.IntN(4)
	switch {
	case change == 0 && len(references) > 0:
		references[editor.random.IntN(len(references))].Attrs.Core = FootnoteAttrs{Label: Some(label)}
		return after, "another reference"
	case change == 1 && len(references) > 0:
		*references[editor.random.IntN(len(references))] = Node{Type: "text", Text: " no more"}
		return after, "a reference that goes"
	case change == 2:
		*text = Node{Type: "footnote_reference", Attrs: Attrs{Core: FootnoteAttrs{Label: Some(label)}}}
		return after, "a reference in place of a text"
	}
	text.Text += " [^" + label + "] as text"
	return after, "a label as text"
}

//nolint:paralleltest // it replaces the default logger with logtest.SetDefault.
func TestTheChangedBlocksAnswerForADocumentWithFootnotes(t *testing.T) {
	logtest.SetDefault(t, &logtest.Recorder{})
	refused, taken, operations, whole, known, checked := 0, 0, 0, 0, 0, 0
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
				if checksWhatItsOperationRead(t, name, next, kept) {
					checked++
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
	t.Logf("%d operations taken, %d of them by their changed blocks, and %d refused; %d documents read back as written, %d of them by their changed blocks; %d edits checked after their operation", taken, operations, refused, whole, known, checked)
	if taken < 500 || 2*operations < taken || 2*known < whole || refused < 10 || checked < 300 {
		t.Error("too few operations, refusals or answers by the changed blocks to compare")
	}
}

func TestAnEditOfAReferenceCountsWhatTheWholeTextMakes(t *testing.T) {
	t.Parallel()
	document := func(words string) string {
		return strings.Repeat("A paragraph that no edit names.\n\n", 20) + words + "\n\n[^one]: There.\n\n[^a\\[b]: Here.\n"
	}
	for _, test := range []struct{ name, before, after string }{
		{"a reference added", "See there.", "See[^one] there."},
		{"a reference added whose label is escaped", "See there.", "See[^a\\[b] there."},
		{"a reference that goes", "See[^one] there.", "See there."},
		{"another reference", "See[^one] there.", "See[^a\\[b] there."},
		{"a mark written as text", "See[^one] there.", "See\\[^one] there."},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			before, rendered := readWhole(t, "before the edit", parsedDoc(t, document(test.before)))
			if !rendered || !before.Layout.reading.Known() {
				t.Fatal("the document does not read back as written")
			}
			edited := &Node{Type: "doc", Children: slices.Clone(before.Tree.Children)}
			words := *edited.Children[20]
			words.Children = parsedDoc(t, document(test.after)).Children[20].Children
			edited.Children[20] = &words
			after, rendered := readWhole(t, "after the edit", edited)
			if !rendered {
				t.Fatal("the edited document has no rendering")
			}

			reading := before.ReadChanges(after, before.RunsTo(edited), nil)

			if reading != after.Layout.reading || !reading.Known() {
				t.Errorf("the changed blocks say %+v of the document, the whole document %+v", reading, after.Layout.reading)
			}
		})
	}
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestDefinitionsAreMeasuredBeforeTheyStandBesideAText(t *testing.T) {
	const starts, changes = 200, 100
	var definitions, markdown strings.Builder
	for index := range starts {
		fmt.Fprintf(&definitions, "[^%sz]: x\n\n", strings.Repeat("\\[^", index))
	}
	code := "```\n" + strings.Repeat("\\[^", starts) + "z]\n```"
	for index := range changes {
		fmt.Fprintf(&markdown, "Changed %d.\n\n%s\n\nKept %d.\n\nKept beside it %d.\n\n", index, code, index, index)
	}
	markdown.WriteString(strings.Repeat("A paragraph that no operation names.\n\n", 5000) + definitions.String())
	start, rendered := readWhole(t, "the document", parsedDoc(t, markdown.String()))
	if !rendered || !start.Layout.reading.Known() {
		t.Fatal("the document does not read back as written")
	}
	words := parsedDoc(t, "Other words.\n").Children[0].Children
	allocated := func(changes int) int {
		doc := *start.Tree
		doc.Children = slices.Clone(doc.Children)
		for index := range changes {
			block := *doc.Children[4*index]
			block.Children = words
			doc.Children[4*index] = &block
		}
		kept := ValidDocument{doc: start.Tree}.ReadBacksOf(start)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		proven := kept.proven.prove(&doc)
		runtime.ReadMemStats(&after)
		if proven {
			t.Fatalf("%d changes are read by their blocks, want more definitions beside them than half of the document", changes)
		}
		return int(after.TotalAlloc - before.TotalAlloc)
	}
	if half, all := allocated(changes/2), allocated(changes); all-half > 10*definitions.Len() {
		t.Errorf("%d changes that each stand beside %d marks allocate %d bytes, and %d changes %d, want at most ten times the %d bytes of the definitions more", changes/2, starts, half, changes, all, definitions.Len())
	}
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestTheOperationsOfAnEditIndexTheFootnotesOnce(t *testing.T) {
	var markdown strings.Builder
	markdown.WriteString(strings.Repeat("A paragraph that no operation names.\n\n", 3000))
	for index := range 3000 {
		fmt.Fprintf(&markdown, "[^%d]: Source.\n\n", index)
	}
	start, rendered := readWhole(t, "the document", parsedDoc(t, markdown.String()))
	if !rendered || !start.Layout.reading.Known() {
		t.Fatal("the document does not read back as written")
	}
	allocated := func(operations int, mark string) uint64 {
		added := make([]*Node, operations)
		for index := range added {
			added[index] = parsedDoc(t, fmt.Sprintf("Added %d%s.\n\n[^1]: Source.\n", index, mark)).Children[0]
		}
		doc, kept := start.Tree, ValidDocument{doc: start.Tree}.ReadBacksOf(start)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for _, block := range added {
			next := *doc
			next.Children = slices.Insert(slices.Clone(doc.Children), 1, block)
			if err := RefuseMisreadWrite(doc, &next, kept); err != nil {
				t.Fatal(err)
			}
			doc = &next
		}
		runtime.ReadMemStats(&after)
		if kept.Tree != nil {
			t.Fatal("an operation has read the whole text, want its blocks alone")
		}
		return after.TotalAlloc - before.TotalAlloc
	}
	few, many := allocated(10, "[^1]")-allocated(10, ""), allocated(40, "[^1]")-allocated(40, "")
	if many > 3*few {
		t.Errorf("a mark in each of 10 operations allocates %d bytes more, and one in each of 40 %d more, want at most three times as much", few, many)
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
	if cut := back.Children[len(back.Children):cap(back.Children)]; slices.ContainsFunc(cut, func(node *Node) bool { return node != nil }) {
		t.Error("the part keeps the definitions that stood beside it")
	}
	if _, _, err := readPart("```\nAn open fence.\n\n[^a]: x", false, []string{"a"}); err == nil {
		t.Error("a part whose open block takes the definition into it reads back")
	}
}

//nolint:paralleltest // it reads what the whole process allocates, which a parallel test would add to.
func TestManyChangesBesideManyFootnotesAreReadByTheirBlocks(t *testing.T) {
	allocated := func(claims int) uint64 {
		var markdown strings.Builder
		for index := range claims {
			fmt.Fprintf(&markdown, "Claim %d stands.[^%d]\n\nKept %d.\n\nKept beside it %d.\n\n", index, index, index, index)
		}
		markdown.WriteString(strings.Repeat("A paragraph that no edit names.\n\n", 6*claims))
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
		if !reading.Known() {
			t.Fatal("the changed blocks do not answer, want each read beside the definition that it names")
		}
		return end.TotalAlloc - start.TotalAlloc
	}
	if once, twice := allocated(300), allocated(600); twice > 3*once {
		t.Errorf("an edit of 300 claims beside 600 footnotes allocates %d bytes, and one of twice as many %d, want at most three times as much", once, twice)
	}
}
