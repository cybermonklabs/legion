package pmdoc

import (
	"errors"
	"strings"
	"testing"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// sharedReadsText holds a table whose short row a parse pads, so a read of it spends table cells
// as well as elements.
const sharedReadsText = "# Shared reads\n\nRevision token r0 and dispatch://DOC-1.\n\n| a | b |\n| - | - |\n| c |\n"

// withoutSharedReads disables sharedReads for the test so every parse reaches the engine, and
// restores the previous cache on cleanup. Callers run alone (no t.Parallel), since the cache is
// the process's.
func withoutSharedReads(t *testing.T) {
	t.Helper()
	previous := sharedReads.Swap(noSharedReads())
	t.Cleanup(func() { sharedReads.Store(previous) })
}

// engineReads is how many reads the process's engine has been asked to run since it was made.
func engineReads(t *testing.T) uint64 {
	t.Helper()
	e, err := engine()
	if err != nil {
		t.Fatalf("start the engine: %v", err)
	}
	return e.Reads()
}

// engineReadsWith runs read with sharedReads replaced by cache and answers how many reads the
// engine was asked to run meanwhile. Its callers run alone, since the engine and the cache are
// the process's.
func engineReadsWith(t *testing.T, cache *sharedReadCache, read func()) uint64 {
	t.Helper()
	before := engineReads(t)
	previous := sharedReads.Swap(cache)
	defer sharedReads.Store(previous)
	read()
	return engineReads(t) - before
}

// freshSharedReads is an empty cache that a write holds (HoldSharedReads), as the steps of one
// write find it.
func freshSharedReads() *sharedReadCache {
	cache := newSharedReadCache(sharedReadBytes, sharedReadEntries)
	cache.holds = 1
	return cache
}

func noSharedReads() *sharedReadCache { return newSharedReadCache(0, 0) }

// TestSharedReadsKeepNothingOnceNoWriteHoldsThem: a read kept while a write holds the caches serves
// the next read under that hold, and once the hold is released the caches hold nothing and a read
// with no hold keeps nothing, so nothing a finished write read stays resident.
func TestSharedReadsKeepNothingOnceNoWriteHoldsThem(t *testing.T) {
	held, restore := SharedCachesForTest()
	defer restore()
	read := func() {
		if _, err := ParseRendering(sharedReadsText); err != nil {
			t.Fatalf("read the fixture: %v", err)
		}
	}
	release := HoldSharedReads()
	before := engineReads(t)
	read()
	read()
	if reads := engineReads(t) - before; reads != 1 {
		t.Errorf("two reads under one hold made %d engine reads, want 1", reads)
	}
	if kept, _, holds := held(); kept == 0 || holds != 1 {
		t.Fatalf("under one hold the cache keeps %d reads with %d holds, want some and 1", kept, holds)
	}
	release()
	release()
	if kept, written, holds := held(); kept != 0 || written != 0 || holds != 0 {
		t.Errorf("after the release the caches keep %d reads and %d writes with %d holds, want none", kept, written, holds)
	}
	before = engineReads(t)
	read()
	read()
	if reads := engineReads(t) - before; reads != 2 {
		t.Errorf("two reads with no hold made %d engine reads, want 2", reads)
	}
	if kept, _, _ := held(); kept != 0 {
		t.Errorf("a read with no hold left %d reads kept, want none", kept)
	}
}

// writeAnswers is what an upload's parse and the measure of its rendering answer.
type writeAnswers struct {
	doc, readBack *Node
	syntax        *SyntaxNode
	rendering     string
	size          DocumentSize
	err           string
}

func uploadReads(markdown string) writeAnswers {
	doc, read, err := ParseWritten(markdown, nil)
	answers := writeAnswers{doc: doc, readBack: read.Tree, syntax: read.Syntax, rendering: read.Markdown, size: MeasureDocument(read.Markdown)}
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
	if (a.syntax == nil) != (b.syntax == nil) {
		differ = append(differ, "syntax")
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
// rendering it stores reads that markdown once between its parse, its read-back (with syntax) and
// its measure, three times without the shared reads, and answers the same trees, rendering, size
// and refusal either way.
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
	cache := freshSharedReads()
	if reads := engineReadsWith(t, cache, func() { shared = uploadReads(rendering) }); reads != 1 {
		t.Errorf("the parse, read-back and measure made %d engine reads, want 1", reads)
	}
	if reads := engineReadsWith(t, noSharedReads(), func() { alone = uploadReads(rendering) }); reads != 3 {
		t.Errorf("without shared reads they made %d engine reads, want 3", reads)
	}
	if differ := shared.differences(alone); len(differ) > 0 || shared.syntax == nil || !shared.size.Counted || shared.size.Elements == 0 {
		t.Errorf("shared reads answer otherwise in %v; syntax %t; measure %+v against %+v", differ, shared.syntax != nil, shared.size, alone.size)
	}
	if reads := engineReadsWith(t, cache, func() {
		if _, syntax, err := ParseRenderingWithSyntax(rendering); err != nil || syntax == nil {
			t.Errorf("ParseRenderingWithSyntax(%q): syntax %t, err %v", rendering, syntax != nil, err)
		}
	}); reads != 0 {
		t.Errorf("ParseRenderingWithSyntax after the upload made %d engine reads, want 0", reads)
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

// TestAReadWithLessGuardHeadroomThanTheSharedReadGetsItsOwnStop: a read allowed as many elements
// as the kept read but whose write's earlier parses left its parse guard almost no nodes is read
// again, and stopped as it is with no shared reads.
func TestAReadWithLessGuardHeadroomThanTheSharedReadGetsItsOwnStop(t *testing.T) {
	late := func() *WriteBudget {
		budget := NewWriteBudget()
		budget.elements.nodes = 2*budget.elements.limit - 2
		return budget
	}
	var sharedErr, aloneErr error
	reads := engineReadsWith(t, freshSharedReads(), func() {
		if _, err := readMarkdown(sharedReadsText, readOptions{frontmatter: true, budget: NewWriteBudget(), at: fromStart}); err != nil {
			t.Fatalf("read with a whole write's budget: %v", err)
		}
		_, sharedErr = readMarkdown(sharedReadsText, readOptions{frontmatter: true, budget: late(), at: fromStart})
	})
	engineReadsWith(t, noSharedReads(), func() {
		_, aloneErr = readMarkdown(sharedReadsText, readOptions{frontmatter: true, budget: late(), at: fromStart})
	})
	if !errors.Is(aloneErr, ErrTooManyElements) {
		t.Fatalf("read alone with 2 nodes of guard headroom answered %v, want the guard's stop", aloneErr)
	}
	if reads != 2 || sharedErr == nil || sharedErr.Error() != aloneErr.Error() {
		t.Errorf("made %d engine reads and answered %v, want 2 and the stop read alone: %v", reads, sharedErr, aloneErr)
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

// TestAStrictReadWithSyntaxAnswersTheSameTreeRefusalAndBudgetAsWithout: asking for the syntax
// tree leaves the strict tree, the exact refusal string and the write budget's charges unchanged,
// across every corpus document and each refusal class.
func TestAStrictReadWithSyntaxAnswersTheSameTreeRefusalAndBudgetAsWithout(t *testing.T) {
	withoutSharedReads(t)
	cases := append([]namedMarkdown{}, corpusMarkdown(t)...)
	cases = append(cases,
		namedMarkdown{name: "raw html block", markdown: "<div>block html</div>\n"},
		namedMarkdown{name: "unknown typed block", markdown: ":::no_such_block\nhi\n:::\n"},
		namedMarkdown{name: "unclosed typed block", markdown: ":::decision{#d1 status=\"proposed\"}\nhi\n"},
		namedMarkdown{name: "deep block nesting", markdown: strings.Repeat("> ", 40) + "deep\n"},
		namedMarkdown{name: "wide table row", markdown: "| a |\n| - |\n| 1 | 2 |\n"},
		namedMarkdown{name: "frontmatter", markdown: "---\ntitle: hi\n---\n\nbody\n"},
		namedMarkdown{name: "lone CR", markdown: "a\rb\n"},
		namedMarkdown{name: "table padding", markdown: sharedReadsText},
	)
	errText := func(err error) string {
		if err == nil {
			return ""
		}
		return err.Error()
	}
	for _, tc := range cases {
		plainBudget, syntaxBudget := NewWriteBudget(), NewWriteBudget()
		plainDoc, plainErr := parseForWriteHolding(tc.markdown, nil, nil, true, "", dropLeadingMark, plainBudget, false)
		syntaxDoc, syntaxErr := parseForWriteHolding(tc.markdown, nil, nil, true, "", dropLeadingMark, syntaxBudget, true)
		if errText(plainErr) != errText(syntaxErr) {
			t.Errorf("%s: write parse error without syntax %q, with syntax %q", tc.name, errText(plainErr), errText(syntaxErr))
		}
		if (plainDoc == nil) != (syntaxDoc == nil) || plainDoc != nil && !plainDoc.Equal(syntaxDoc) {
			t.Errorf("%s: write parse tree differs with syntax", tc.name)
		}
		if plainBudget.elements.made != syntaxBudget.elements.made || plainBudget.cells != syntaxBudget.cells {
			t.Errorf("%s: budget without syntax (%d elements, %d cells) != with syntax (%d, %d)",
				tc.name, plainBudget.elements.made, plainBudget.cells, syntaxBudget.elements.made, syntaxBudget.cells)
		}
		plainBack, plainBackErr := ParseRendering(tc.markdown)
		syntaxBack, syntaxTree, syntaxBackErr := ParseRenderingWithSyntax(tc.markdown)
		if errText(plainBackErr) != errText(syntaxBackErr) {
			t.Errorf("%s: read-back error without syntax %q, with syntax %q", tc.name, errText(plainBackErr), errText(syntaxBackErr))
		}
		if (plainBack == nil) != (syntaxBack == nil) || plainBack != nil && !plainBack.Equal(syntaxBack) {
			t.Errorf("%s: read-back tree differs with syntax", tc.name)
		}
		if syntaxBackErr == nil && syntaxTree == nil {
			t.Errorf("%s: ParseRenderingWithSyntax returned no syntax tree", tc.name)
		}
	}
	small := func() *WriteBudget {
		return &WriteBudget{limit: maxTablePaddingCells, scope: "this write", elements: newElementCount(2)}
	}
	b1, b2 := small(), small()
	_, e1 := parseForWriteHolding(sharedReadsText, nil, nil, true, "", dropLeadingMark, b1, false)
	_, e2 := parseForWriteHolding(sharedReadsText, nil, nil, true, "", dropLeadingMark, b2, true)
	if !errors.Is(e1, ErrTooManyElements) || errText(e1) != errText(e2) || b1.elements.made != b2.elements.made {
		t.Errorf("element refusal without syntax %q (%d), with syntax %q (%d)", errText(e1), b1.elements.made, errText(e2), b2.elements.made)
	}
}

// A read that keeps a leading U+FEFF unshifts its places without moving the cached syntax, so a
// second read gets the same offsets.
func TestSharedReadsKeepSyntaxImmutableAcrossOffsetShifts(t *testing.T) {
	const text = "\ufeff---\ntitle: hi\n---\n\nParagraph.\n"
	cache := freshSharedReads()
	var first, second *SyntaxNode
	reads := engineReadsWith(t, cache, func() {
		r1, err := readMarkdown(text, readOptions{frontmatter: false, budget: readBackBudget(), at: fromStart, syntax: true, leading: keepLeadingMark})
		if err != nil {
			t.Fatalf("first read: %v", err)
		}
		r2, err := readMarkdown(text, readOptions{frontmatter: false, budget: readBackBudget(), at: fromStart, syntax: true, leading: keepLeadingMark})
		if err != nil {
			t.Fatalf("second read: %v", err)
		}
		first, second = r1.syntax, r2.syntax
	})
	if reads != 1 {
		t.Fatalf("two reads made %d engine reads, want 1", reads)
	}
	if first == nil || second == nil || first.From != second.From || first.To != second.To || len(first.Children) != len(second.Children) {
		t.Fatalf("shifted syntax changed across reads: %+v vs %+v", first, second)
	}
	for index := range first.Children {
		if first.Children[index].From != second.Children[index].From || first.Children[index].To != second.Children[index].To {
			t.Errorf("child %d offsets changed across reads: [%d,%d) vs [%d,%d)", index,
				first.Children[index].From, first.Children[index].To, second.Children[index].From, second.Children[index].To)
		}
	}
}

// TestSharedReadSizeCountsNestedSpansAndSyntaxStorage: the size charged to sharedReads includes
// nested span paths, attributes and syntax tree storage, and eviction holds the cache within both
// its byte and entry bounds.
func TestSharedReadSizeCountsNestedSpansAndSyntaxStorage(t *testing.T) {
	text := "hello"
	raw := []byte(`{"type":"doc"}`)
	value := "nested value payload"
	result := mdengine.ReadResult{
		Doc: raw,
		Blocks: []mdengine.BlockSpan{{
			Path:       []int{0, 1, 2, 3},
			Attributes: []mdengine.WrittenAttribute{{Name: "status", Value: "proposed"}},
		}},
		Syntax: &mdengine.SyntaxNode{
			Type: "root",
			Children: []mdengine.SyntaxNode{{
				Type:       "paragraph",
				Value:      &value,
				Attributes: map[string]*string{"urgency": &value},
			}},
		},
	}
	withoutSyntax := result
	withoutSyntax.Syntax = nil
	base := sharedReadSize(text, withoutSyntax)
	withSyntax := sharedReadSize(text, result)
	minNested := int64(len(text) + cap(raw) + 4*int(unsafe.Sizeof(int(0))) + len("status") + len("proposed"))
	if base <= minNested {
		t.Errorf("size without syntax = %d, want above nested payload floor %d", base, minNested)
	}
	minSyntax := int64(2*unsafe.Sizeof(mdengine.SyntaxNode{})) + int64(len("root")+len("paragraph")+len("urgency")+2*len(value))
	if withSyntax-base < minSyntax {
		t.Errorf("syntax delta = %d, want at least %d", withSyntax-base, minSyntax)
	}
	cache := newSharedReadCache(withSyntax+withSyntax/2, 2)
	cache.holds = 1
	key1 := sharedReadKey{source: "one", syntax: true}
	key2 := sharedReadKey{source: "two", syntax: true}
	cache.put(key1, nil, result)
	cache.put(key2, nil, result)
	if cache.held > cache.maxBytes || cache.order.Len() != 1 {
		t.Errorf("cache holds %d bytes (%d entries) past bound %d; want 1 entry within bound", cache.held, cache.order.Len(), cache.maxBytes)
	}
	if _, ok := cache.get(key1, nil); ok {
		t.Errorf("older entry was not evicted when the byte bound was passed")
	}
	if _, ok := cache.get(key2, nil); !ok {
		t.Errorf("newer entry was dropped")
	}
}

// TestWithoutSharedReadsSendsEveryReadToTheEngine: a row that calls withoutSharedReads reaches
// the engine on every parse, even after a warm call on the same Markdown.
func TestWithoutSharedReadsSendsEveryReadToTheEngine(t *testing.T) {
	withoutSharedReads(t)
	if _, err := ParseRendering(sharedReadsText); err != nil {
		t.Fatalf("warm read: %v", err)
	}
	before := engineReads(t)
	if _, err := ParseRendering(sharedReadsText); err != nil {
		t.Fatalf("measured read: %v", err)
	}
	if got := engineReads(t) - before; got != 1 {
		t.Errorf("measured read after warm call made %d engine reads, want 1", got)
	}
}

func TestNoFrontMatterReadsKeepTheirTreePlacesAndElements(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, mark, ending string }{
		{"LF", "", "\n"}, {"BOM LF", "\ufeff", "\n"},
		{"CRLF", "", "\r\n"}, {"BOM CRLF", "\ufeff", "\r\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			markdown := row.mark + strings.Join([]string{"---", "x", "---", ""}, row.ending)
			start, end := len(row.mark), len(markdown)-len(row.ending)
			for _, inline := range []bool{false, true} {
				for _, frontmatter := range []bool{false, true, false} {
					policy := serverRead
					policy.Inline = inline
					reading, err := readMarkdown(markdown, readOptions{policy: policy, frontmatter: frontmatter, at: fromStart, syntax: true, measure: true})
					if err != nil {
						t.Fatal(err)
					}
					types, syntaxTypes, elements := []string{"hr", "heading"}, []string{"thematicBreak", "heading"}, 7
					spans := []mdengine.BlockSpan{{Path: []int{0}, From: start, To: start + 3}, {Path: []int{1}, From: start + 3 + len(row.ending), To: end}}
					wantDoc := `{"type":"doc","content":[{"type":"hr"},{"type":"heading","attrs":{"id":"","level":2},"content":[{"type":"text","text":"x"}]}]}`
					if inline {
						types, syntaxTypes, elements = []string{"paragraph"}, []string{"paragraph"}, 6
						spans = []mdengine.BlockSpan{{Path: []int{0}, From: start, To: end}}
						wantDoc = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"--- x ---"}]}]}`
						if row.ending == "\r\n" {
							wantDoc = `{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":"---\r x\r ---"}]}]}`
						}
					} else if frontmatter {
						types, syntaxTypes, elements = []string{"frontmatter"}, []string{"yaml"}, 0
						spans = []mdengine.BlockSpan{{Path: []int{0}, From: start, To: end}}
						wantDoc = `{"type":"doc","content":[{"type":"frontmatter","content":[{"type":"text","text":"---\nx\n---"}]}]}`
					}
					if len(reading.doc.Children) != len(types) || reading.syntax == nil || len(reading.syntax.Children) != len(types) || len(reading.spans) != len(spans) || reading.elements != elements {
						t.Fatalf("frontmatter=%t inline=%t: tree=%+v syntax=%+v spans=%+v elements=%d, want %v and %d elements", frontmatter, inline, reading.doc, reading.syntax, reading.spans, reading.elements, types, elements)
					}
					if reading.syntax.From != start || reading.syntax.To != len(markdown) {
						t.Errorf("syntax root=[%d,%d), want [%d,%d)", reading.syntax.From, reading.syntax.To, start, len(markdown))
					}
					gotDoc, err := reading.doc.JSON()
					if err != nil || string(gotDoc) != wantDoc {
						t.Errorf("frontmatter=%t inline=%t: document=%s error=%v, want %s", frontmatter, inline, gotDoc, err, wantDoc)
					}
					for index, typ := range types {
						block, syntax, span := reading.doc.Children[index], reading.syntax.Children[index], reading.spans[index]
						want := spans[index]
						if block.Type != typ || syntax.Type != syntaxTypes[index] || syntax.From != want.From || syntax.To != want.To || span.From != want.From || span.To != want.To || len(span.Path) != 1 || span.Path[0] != index {
							t.Errorf("frontmatter=%t inline=%t block %d: type=%s syntax=%+v span=%+v, want %s %s %+v", frontmatter, inline, index, block.Type, syntax, span, typ, syntaxTypes[index], want)
						}
					}
				}
			}
			refused := row.mark + strings.Join([]string{"---", "::leaf", "", "---", ""}, row.ending)
			_, err := readMarkdown(refused, readOptions{at: fromStart, syntax: true})
			var refusal *mdengine.Refusal
			if !errors.Is(err, ErrSchema) || !errors.As(err, &refusal) || refusal.Line != 2 {
				t.Errorf("content read: %v, want the line-2 schema refusal", err)
			}
			if _, err := readMarkdown(refused, readOptions{frontmatter: true, at: fromStart, syntax: true}); err != nil {
				t.Errorf("front-matter read: %v, want the leaf line kept in front matter", err)
			}
		})
	}
}

func TestSharedReadsSeparateFrontMatterPolicy(t *testing.T) {
	const markdown = "---\nx\n---\n"
	reads := engineReadsWith(t, freshSharedReads(), func() {
		for _, frontmatter := range []bool{false, true, false, true} {
			reading, err := readMarkdown(markdown, readOptions{frontmatter: frontmatter, budget: readBackBudget(), at: fromStart, syntax: true})
			if err != nil {
				t.Fatal(err)
			}
			want := "hr"
			if frontmatter {
				want = "frontmatter"
			}
			if len(reading.doc.Children) == 0 || reading.doc.Children[0].Type != want {
				t.Errorf("frontmatter=%t: %+v, want the first block to be %s", frontmatter, reading.doc, want)
			}
		}
	})
	if reads != 2 {
		t.Errorf("alternating front-matter reads made %d engine reads, want 2", reads)
	}
}
