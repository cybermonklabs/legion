package pmdoc

import (
	"errors"
	"testing"
)

// sharedReadsText holds a table whose short row a parse pads, so a read of it spends table cells
// as well as elements.
const sharedReadsText = "# Shared reads\n\nRevision token r0 and dispatch://DOC-1.\n\n| a | b |\n| - | - |\n| c |\n"

// engineReadsWith runs read with sharedReads replaced by cache and answers how many reads the
// engine was asked to run meanwhile. Its callers run alone, since the engine and the cache are
// the process's.
func engineReadsWith(t *testing.T, cache *sharedReadCache, read func()) uint64 {
	t.Helper()
	e, err := engine()
	if err != nil {
		t.Fatalf("start the engine: %v", err)
	}
	previous := sharedReads.Swap(cache)
	defer sharedReads.Store(previous)
	before := e.Reads()
	read()
	return e.Reads() - before
}

func freshSharedReads() *sharedReadCache {
	return newSharedReadCache(sharedReadBytes, sharedReadEntries)
}

func noSharedReads() *sharedReadCache { return newSharedReadCache(0, 0) }

// writeAnswers is what an upload's parse and the measure of its rendering answer.
type writeAnswers struct {
	doc, readBack *Node
	rendering     string
	size          DocumentSize
	err           string
}

func uploadReads(markdown string) writeAnswers {
	doc, read, err := ParseWritten(markdown, nil)
	answers := writeAnswers{doc: doc, readBack: read.Tree, rendering: read.Markdown, size: MeasureDocument(read.Markdown)}
	if err != nil {
		answers.err = err.Error()
	}
	return answers
}

func (a writeAnswers) differences(b writeAnswers) []string {
	var differ []string
	if (a.doc == nil) != (b.doc == nil) || a.doc != nil && !a.doc.Equal(b.doc) {
		differ = append(differ, "parse")
	}
	if (a.readBack == nil) != (b.readBack == nil) || a.readBack != nil && !a.readBack.Equal(b.readBack) {
		differ = append(differ, "read-back")
	}
	if a.rendering != b.rendering {
		differ = append(differ, "rendering")
	}
	if a.size != b.size {
		differ = append(differ, "measure")
	}
	if a.err != b.err {
		differ = append(differ, "refusal")
	}
	return differ
}

// TestAnUploadOfItsOwnRenderingReadsItOnceForItsParseReadBackAndMeasure: an upload of the
// rendering it stores reads that markdown once between its parse, its read-back and its measure,
// three times without the shared reads, and answers the same trees, rendering, size and refusal
// either way.
func TestAnUploadOfItsOwnRenderingReadsItOnceForItsParseReadBackAndMeasure(t *testing.T) {
	var rendering string
	var again writeAnswers
	engineReadsWith(t, noSharedReads(), func() {
		rendering = uploadReads(sharedReadsText).rendering
		again = uploadReads(rendering)
	})
	if again.err != "" || again.rendering != rendering {
		t.Fatalf("the fixture's rendering renders as %q (%s), want itself %q", again.rendering, again.err, rendering)
	}
	var shared, alone writeAnswers
	if reads := engineReadsWith(t, freshSharedReads(), func() { shared = uploadReads(rendering) }); reads != 1 {
		t.Errorf("the parse, read-back and measure made %d engine reads, want 1", reads)
	}
	if reads := engineReadsWith(t, noSharedReads(), func() { alone = uploadReads(rendering) }); reads != 3 {
		t.Errorf("without shared reads they made %d engine reads, want 3", reads)
	}
	if differ := shared.differences(alone); len(differ) > 0 || !shared.size.Counted || shared.size.Elements == 0 {
		t.Errorf("shared reads answer otherwise in %v; measure %+v against %+v", differ, shared.size, alone.size)
	}
}

// TestASharedReadSpendsEachReadersOwnBudget: two writes that read the same markdown share one
// engine read, and each budget is charged the elements and padding cells that read makes.
func TestASharedReadSpendsEachReadersOwnBudget(t *testing.T) {
	first, second := NewWriteBudget(), NewWriteBudget()
	read := func(budget *WriteBudget) error {
		_, err := readMarkdown(sharedReadsText, readOptions{frontmatter: true, budget: budget, at: fromStart})
		return err
	}
	var errs [2]error
	reads := engineReadsWith(t, freshSharedReads(), func() { errs[0], errs[1] = read(first), read(second) })
	if errs[0] != nil || errs[1] != nil || reads != 1 {
		t.Fatalf("two reads made %d engine reads (%v, %v), want 1 and no refusal", reads, errs[0], errs[1])
	}
	if first.elements.made == 0 || first.cells == 0 || first.elements.made != second.elements.made || first.cells != second.cells {
		t.Errorf("the budgets were charged %d elements and %d cells, then %d and %d: want each the same, above 0",
			first.elements.made, first.cells, second.elements.made, second.cells)
	}
}

// TestAReadAllowedFewerElementsThanTheSharedReadGetsItsOwnRefusal: a read whose budget allows
// fewer elements than the kept read had is read again, and refused as it is with no shared reads.
func TestAReadAllowedFewerElementsThanTheSharedReadGetsItsOwnRefusal(t *testing.T) {
	small := func() *WriteBudget {
		return &WriteBudget{limit: maxTablePaddingCells, scope: "this write", elements: newElementCount(2)}
	}
	var sharedErr, aloneErr error
	reads := engineReadsWith(t, freshSharedReads(), func() {
		if _, err := readMarkdown(sharedReadsText, readOptions{frontmatter: true, budget: NewWriteBudget(), at: fromStart}); err != nil {
			t.Fatalf("read with a whole write's budget: %v", err)
		}
		_, sharedErr = readMarkdown(sharedReadsText, readOptions{frontmatter: true, budget: small(), at: fromStart})
	})
	engineReadsWith(t, noSharedReads(), func() {
		_, aloneErr = readMarkdown(sharedReadsText, readOptions{frontmatter: true, budget: small(), at: fromStart})
	})
	if reads != 2 || !errors.Is(sharedErr, ErrTooManyElements) || aloneErr == nil || sharedErr.Error() != aloneErr.Error() {
		t.Errorf("made %d engine reads and refused %v, want 2 and the refusal read alone: %v", reads, sharedErr, aloneErr)
	}
}

// TestARefusedReadIsNotKept: a rendering the strict reader refuses is read again each time, and
// refused alike each time.
func TestARefusedReadIsNotKept(t *testing.T) {
	const refused = "<div>block html</div>\n"
	cache := freshSharedReads()
	var errs [2]error
	reads := engineReadsWith(t, cache, func() {
		_, errs[0] = ParseRendering(refused)
		_, errs[1] = ParseRendering(refused)
	})
	if reads != 2 || errs[0] == nil || errs[1] == nil || errs[0].Error() != errs[1].Error() || cache.order.Len() != 0 {
		t.Errorf("made %d engine reads, kept %d, refused %v then %v: want 2, none kept, and one refusal twice",
			reads, cache.order.Len(), errs[0], errs[1])
	}
}

// TestAReadUnderAnotherSchemaIsReadAgain: a read kept under one installed schema serves no read
// after another install, the reinstall of the first one included.
func TestAReadUnderAnotherSchemaIsReadAgain(t *testing.T) {
	cache := freshSharedReads()
	read := func() {
		if _, err := ParseRendering(sharedReadsText); err != nil {
			t.Fatalf("read the fixture: %v", err)
		}
	}
	if reads := engineReadsWith(t, cache, func() { read(); read() }); reads != 1 {
		t.Fatalf("two reads under one manifest made %d engine reads, want 1", reads)
	}
	restore, err := UseManifestForTest(SchemaJSON())
	if err != nil {
		t.Fatalf("install another manifest: %v", err)
	}
	another := engineReadsWith(t, cache, read)
	restore()
	back := engineReadsWith(t, cache, read)
	if another != 1 || back != 1 {
		t.Errorf("made %d engine reads under another manifest and %d after reinstalling the first, want 1 each", another, back)
	}
}
