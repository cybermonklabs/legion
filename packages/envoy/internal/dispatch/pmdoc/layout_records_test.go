package pmdoc

import (
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
)

// The probe's comparisons (edit_cost_test.go) hold layouts to each other with their records
// measured, as every other test here does.
func init() {
	layoutsAlike = sameLayout
}

// blocksOf reads doc's top-level blocks, the reader MeasureBlocks takes.
func blocksOf(doc *Node) func(index int) (*Node, error) {
	return func(index int) (*Node, error) {
		if index < 0 || index >= len(doc.Children) {
			return nil, ErrSchema
		}
		return doc.Children[index], nil
	}
}

// measureLayout measures layout's records from doc, the document it was recorded with, whose
// rendering markdown is, failing t where it cannot.
func measureLayout(t testing.TB, markdown string, layout *Layout, doc *Node) {
	t.Helper()
	if err := layout.MeasureBlocks(markdown, blocksOf(doc)); err != nil {
		t.Fatalf("measure the layout's blocks: %v", err)
	}
}

// sameLayout reports whether got and want record one document alike, markdown being its rendering
// and doc its tree: everything the render records and the records of the blocks' bytes. A layout
// a splice of a measured layout answered is measured already, so its carried records are what is
// compared, against want measured from doc. Where neither layout is measured, neither is measured
// here: MeasureBlocks reads markdown and doc over the boundaries, flags and footnote keys the
// layouts' other fields hold, which are compared, so the records it would make of one are the
// records it would make of the other. A measured layout's carry units are its records'
// (carryUnits), which a carry census beside them holds again
// (TestACarryCensusAnswersAsTheMeasuredLayout) and a splice of a measured layout does not keep,
// so the census is compared where both layouts hold one.
func sameLayout(t testing.TB, got, want *Layout, markdown string, doc *Node) bool {
	t.Helper()
	if got == nil || want == nil {
		return got == want
	}
	if got.BlocksMeasured() || want.BlocksMeasured() {
		measureLayout(t, markdown, got, doc)
		measureLayout(t, markdown, want, doc)
	}
	gotView, wantView := *got, *want
	gotView.records, wantView.records = nil, nil
	gotView.census, wantView.census = nil, nil
	gotView.tasks, wantView.tasks = nil, nil
	if got.tasks == nil || want.tasks == nil {
		if got.tasks != want.tasks {
			return false
		}
	} else if got.tasks.schema != want.tasks.schema || got.tasks.spelling != want.tasks.spelling || !reflect.DeepEqual(got.tasks.blocks, want.tasks.blocks) {
		return false
	}
	if got.census != nil && want.census != nil && (len(*got.census) > 0 || len(*want.census) > 0) && !reflect.DeepEqual(*got.census, *want.census) {
		return false
	}
	return reflect.DeepEqual(gotView, wantView) && reflect.DeepEqual(got.recorded(), want.recorded())
}

// recordsTestDocument holds the blocks every record kind describes: a task list, a question
// block, an ask and a marked check, between plain paragraphs.
const recordsTestDocument = "Intro paragraph.\n\n- [x] done\n- [ ] open\n\n" +
	":::ask{#q1}\nWhich day?\n:::\n\nMiddle paragraph.\n\n" +
	":::check{#c1 subject=\"code\"}\nIt builds.\n:::\n\nLast paragraph.\n"

func TestALayoutMeasuresItsBlocksOnTheFirstReadThatNeedsThem(t *testing.T) {
	t.Parallel()
	doc, err := Parse(recordsTestDocument)
	if err != nil {
		t.Fatal(err)
	}
	markdown, offsets, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	if layout.BlocksMeasured() {
		t.Fatal("the render measured the blocks' records; it must leave them to the first read that needs them")
	}
	if _, ok := layout.TasksRecorded(); ok {
		t.Error("TasksRecorded answers an unmeasured layout as recorded")
	}
	if _, ok := layout.QuestionBlocks(); ok {
		t.Error("QuestionBlocks answers an unmeasured layout")
	}
	// The marked checks are carry facts, which the census the render recorded answers before the
	// records are measured (carryUnits), as the measured layout answers them below.
	if blocks, ok := layout.MarkedCheckBlocks(); !ok || !slices.Equal(blocks, []int{4}) {
		t.Errorf("the census's marked checks stand in blocks %v (%v); want block 4", blocks, ok)
	}
	censusIDs, censusOK := layout.MarkedCheckIDs(4)
	if _, ok := layout.MarkedCheckIDs(0); !ok || !censusOK || len(censusIDs) == 0 {
		t.Errorf("the census answers the marked check of block 4 as %v (%v), and block 0's (%v)", censusIDs, censusOK, ok)
	}
	if _, ok := layout.AskAttributeBlocks([]string{"state"}); ok {
		t.Error("AskAttributeBlocks answers an unmeasured layout")
	}
	if _, _, _, size := layout.Measure(markdown); size != MeasureDocument(markdown) {
		t.Errorf("an unmeasured layout measures %+v; MeasureDocument %+v", size, MeasureDocument(markdown))
	}
	if _, last := layout.QuestionBlocksIn(markdown, 0, 0); last != -1 {
		t.Errorf("QuestionBlocksIn scans an unmeasured layout's blocks from no recorded state (scanned to %d)", last)
	}
	// The server's read of a block needs no record, and reads as the whole parse; each read-back
	// verdict that takes a block's share from the records takes the whole path.
	whole, wholeErr := ParseRendering(markdown)
	read, stands, readErr := readTouchedBlock(markdown, layout, 2)
	if wholeErr != nil || readErr != nil || stands || active.Load().readDifference(document(whole.Children[2]), document(read...), skip{}) != "" {
		t.Errorf("the server's read of block 2 of an unmeasured layout answers %v (%v), its records saying it reads at its place: %v; want the whole parse's block %v (%v), and no record", read, readErr, stands, whole.Children[2], wholeErr)
	}
	if _, cause := layout.StoredVerdictFromBlocks(layout, WholeDocument(doc), WholeDocument(doc)); cause != "unmeasured blocks" {
		t.Errorf("the stored verdict of an unmeasured layout answers the cause %q; want the whole judgment of its unmeasured blocks", cause)
	}
	if layout.WriteReadsBackFromBlocks(WholeDocument(doc), WholeDocument(doc), changedRuns(len(doc.Children), []int{2})) {
		t.Error("the write verdict of an unmeasured layout decides from its blocks")
	}

	// A splice of a layout whose records are not measured answers one whose records are not
	// measured either, which then measures as the whole render of the new document does.
	next := replaceBlocks(doc, map[int]*Node{3: oneBlock(t, "Changed middle paragraph.\n")})
	spliced, _, splicedLayout, ok := layout.Splice(markdown, offsets, changedRuns(len(doc.Children), []int{3}), blocksOf(next))
	if !ok {
		t.Fatal("the splice of the middle paragraph declined")
	}
	if splicedLayout.BlocksMeasured() {
		t.Error("the splice of an unmeasured layout measured the records of the new one")
	}
	want, _, wantLayout, err := RenderWithLayout(next)
	if err != nil || spliced != want || !sameLayout(t, splicedLayout, wantLayout, want, next) {
		t.Errorf("the splice of an unmeasured layout answers %q, the whole render %q (%v), or another layout", spliced, want, err)
	}

	// The first read measures once, through any copy, and every copy shares what it measured.
	copied := layout.WithTransactionReaderRefusals([]int{1}, []error{ErrSchema})
	if copied == layout {
		t.Fatal("WithTransactionReaderRefusals answered the layout itself")
	}
	reads := 0
	counting := func(index int) (*Node, error) {
		reads++
		return blocksOf(doc)(index)
	}
	if err := copied.MeasureBlocks(markdown+"x", counting); !errors.Is(err, ErrSchema) || reads != 0 || copied.BlocksMeasured() {
		t.Errorf("MeasureBlocks of another markdown answers %v after %d reads (measured %v); want ErrSchema and no read", err, reads, copied.BlocksMeasured())
	}
	failing := errors.New("the reader fails")
	if err := copied.MeasureBlocks(markdown, func(int) (*Node, error) { return nil, failing }); !errors.Is(err, failing) || copied.BlocksMeasured() {
		t.Errorf("MeasureBlocks of a failing reader answers %v (measured %v); want the reader's error and nothing recorded", err, copied.BlocksMeasured())
	}
	if err := copied.MeasureBlocks(markdown, counting); err != nil || reads != len(doc.Children) {
		t.Fatalf("MeasureBlocks answers %v after %d reads; want every one of the %d blocks read once", err, reads, len(doc.Children))
	}
	if !layout.BlocksMeasured() || layout.recorded() != copied.recorded() {
		t.Error("the copy measured records the layout it was copied from does not share")
	}
	if err := layout.MeasureBlocks(markdown, counting); err != nil || reads != len(doc.Children) {
		t.Errorf("a second MeasureBlocks answers %v after %d reads; want none", err, reads-len(doc.Children))
	}
	if progress, ok := layout.TasksRecorded(); !ok || progress != CountTasks(doc) {
		t.Errorf("the measured layout records tasks %+v (%v); the document holds %+v", progress, ok, CountTasks(doc))
	}
	if blocks, ok := layout.QuestionBlocks(); !ok || !slices.Equal(blocks, QuestionBlocks(markdown)) {
		t.Errorf("the measured layout declares %+v (%v); the whole read %+v", blocks, ok, QuestionBlocks(markdown))
	}
	if blocks, ok := layout.MarkedCheckBlocks(); !ok || !slices.Equal(blocks, []int{4}) {
		t.Errorf("the measured layout's marked checks stand in blocks %v (%v); want block 4", blocks, ok)
	}
	if ids, ok := layout.MarkedCheckIDs(4); !ok || !slices.Equal(ids, censusIDs) {
		t.Errorf("the measured layout's marked check of block 4 is %v (%v); the census's %v", ids, ok, censusIDs)
	}

	// A splice of a measured layout carries the records into the new one and measures the
	// blocks it rendered: the records MeasureBlocks gives the whole render of the new document.
	_, _, carried, ok := layout.Splice(markdown, offsets, changedRuns(len(doc.Children), []int{3}), blocksOf(next))
	if !ok || !carried.BlocksMeasured() {
		t.Fatalf("the splice of a measured layout answers ok %v, measured %v; want its records carried", ok, carried.BlocksMeasured())
	}
	_, _, wantMeasured, _ := RenderWithLayout(next)
	if !sameLayout(t, carried, wantMeasured, want, next) {
		t.Error("the records the splice carried and measured are not the whole render's")
	}
}

func TestMeasureBlocksReadsEachBlockOnceWhateverCallsRace(t *testing.T) {
	t.Parallel()
	doc, err := Parse(recordsTestDocument)
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, layout, err := RenderWithLayout(doc)
	if err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int64
	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			if err := layout.MeasureBlocks(markdown, func(index int) (*Node, error) {
				reads.Add(1)
				return doc.Children[index], nil
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wait.Wait()
	if got := reads.Load(); got != int64(len(doc.Children)) {
		t.Errorf("eight racing MeasureBlocks calls read %d blocks; want each of the %d once", got, len(doc.Children))
	}
}

// oneBlock is the one top-level block markdown reads as.
func oneBlock(t testing.TB, markdown string) *Node {
	t.Helper()
	doc, err := Parse(markdown)
	if err != nil || len(doc.Children) != 1 {
		t.Fatalf("%q reads as %v (%v); want one block", markdown, doc, err)
	}
	return doc.Children[0]
}

// TestBlocksThatHoldNoBlockReadAsTheWholeParse holds the server's read of each block of a measured
// layout to the whole parse on the blocks whose bytes read as no node: a document of empty
// paragraphs only, whose whole parse reads one empty paragraph from no byte, which no block's
// bytes read as, and a paragraph holding only a line feed, which the render writes as one and the
// whole parse reads as nothing beside other blocks. Each block is read on the server's own path,
// never the whole parse's, and the stored verdict from the blocks takes the whole path or answers
// the whole judgment, which refuses a document no block of which is written at its end.
func TestBlocksThatHoldNoBlockReadAsTheWholeParse(t *testing.T) {
	t.Parallel()
	headed, err := Parse("# A heading\n\nA paragraph.\n")
	if err != nil {
		t.Fatal(err)
	}
	lineFeed := func() *Node { return paragraphOf(textOf("\n")) }
	for _, row := range []struct {
		name string
		doc  *Node
	}{
		{"two empty paragraphs", document(paragraphOf(), paragraphOf())},
		{"three empty paragraphs", document(paragraphOf(), paragraphOf(), paragraphOf())},
		{"an empty paragraph and one holding a line feed", document(paragraphOf(), lineFeed())},
		{"a paragraph holding a line feed alone", document(lineFeed())},
		{"a paragraph holding a line feed, a heading and a paragraph", document(append([]*Node{lineFeed()}, headed.Children...)...)},
	} {
		markdown, _, layout, err := RenderWithLayout(row.doc)
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		measureLayout(t, markdown, layout, row.doc)
		groups, err := renderingBlocks(markdown, layout)
		if err != nil {
			t.Fatal(err)
		}
		for index := range layout.ends {
			got, stands, err := readTouchedBlock(markdown, layout, index)
			if !stands {
				t.Fatalf("UNKNOWN: %s (%q): the layout's records say block %d does not read at its place, so the row tests nothing of the blocks' own reads", row.name, markdown, index)
			}
			if err != nil {
				t.Fatalf("%s: the server's read of block %d: %v", row.name, index, err)
			}
			if !document(got...).Equal(document(groups[index]...)) {
				t.Errorf("%s (%q): the server's read of block %d answers %d nodes %v, the whole parse %d nodes %v", row.name, markdown, index, len(got), got, len(groups[index]), groups[index])
			}
		}
		whole, wholeErr := RefuseMisreadStored(row.doc, markdown, row.doc, markdown)
		verdict, cause := layout.StoredVerdictFromBlocks(layout, WholeDocument(row.doc), WholeDocument(row.doc))
		if cause == "" && (wholeErr != nil || whole.Refusal != nil || verdict.Refusal != nil || verdict.Block != whole.Block || !slices.Equal(verdict.Excused, whole.Excused)) {
			t.Errorf("%s (%q): the stored verdict from the blocks answers %+v; the whole judgment %+v (%v)", row.name, markdown, verdict, whole, wholeErr)
		}
	}
}

// BenchmarkMeasureBlocksOfLongProse is what the first read of a long document's records costs,
// paid once per layout by an agent edit (MeasureBlocks) rather than by the render.
func BenchmarkMeasureBlocksOfLongProse(b *testing.B) {
	doc := longProse(b)
	b.ReportAllocs()
	for b.Loop() {
		markdown, _, layout, err := RenderWithLayout(doc)
		if err != nil {
			b.Fatal(err)
		}
		if err := layout.MeasureBlocks(markdown, blocksOf(doc)); err != nil {
			b.Fatal(err)
		}
	}
}
