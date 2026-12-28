//go:build !race

package pmdoc

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// The allocation measures: a per-block primitive allocates
// nothing in proportion to the document, so the bytes one call allocates stay within the bounds
// below however large the untouched blocks grow. The race build counts allocations of its own, so
// these measures are of the ordinary build alone (`//go:build !race`).

// editCostAllocBound is what a primitive of one block may allocate on a document of any size.
const editCostAllocBound = 64 << 10

// allocatedBytes is the bytes run allocates in one call, and the allocations it makes
// (testing.AllocsPerRun, which calls run once to warm it and once to count).
func allocatedBytes(run func()) (bytes uint64, allocations float64) {
	allocations = testing.AllocsPerRun(1, run)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc, allocations
}

// TestThePrimitivesAllocateInProportion bounds the streamed token, locators and per-block index
// scan: the token of a 1 MiB document and of one untouched
// text run of about 1 MiB within 64 KiB, the token of 100 and of 10,000 untouched attributed
// elements within 4 KiB of each other, the anchor quotes of the same anchors among 100 and among
// 10,000 untouched linked runs within 4 KiB of each other, a quote located on the 1 MiB document
// within 64 KiB beyond the read of the block it is found in, and the mentions and the question
// blocks of one block of that document within 64 KiB. Whole-document stand-ins exceed these bounds
// and fail through the EDITCOST-EXPECTED marker.
//
//nolint:paralleltest // it measures what the whole process allocates (runtime.MemStats.TotalAlloc and testing.AllocsPerRun).
func TestThePrimitivesAllocateInProportion(t *testing.T) {
	probe := editCostProbe(t)
	token := primitive(t, probe, "StreamedToken", wholeStreamedToken)
	readBlock := primitive(t, probe, "ReadBlockInTransaction", wholeReadBlockInTransaction)
	findQuote := primitive(t, probe, "FindQuote", wholeFindQuote)
	rangeBlocks := primitive(t, probe, "RangeBlocks", wholeRangeBlocks)
	blockBounds := primitive(t, probe, "BlockBounds", wholeBlockBounds)
	anchorQuotes := primitive(t, probe, "AnchorQuotes", wholeAnchorQuotes)

	million := generatedDocument(t, 1<<20)
	markdown, _, layout, err := RenderWithLayout(million)
	if err != nil {
		t.Fatalf("render the 1 MiB document: %v", err)
	}
	measureRendering(t, editCostRendering{markdown: markdown, layout: layout}, million)
	doc, fragment := yjsDocument(t, million)
	bytes, allocations := allocatedBytes(func() {
		if _, err := token(doc, fragment, nil, nil); err != nil {
			t.Fatalf("the streamed token of the 1 MiB document: %v", err)
		}
	})
	t.Logf("P1 on a document of %d bytes of markdown and %d blocks: %d bytes, %.0f allocations", len(markdown), len(million.Children), bytes, allocations)
	if bytes > editCostAllocBound {
		failAsExpectedAtBase(t, "c-edit-cost", "TestThePrimitivesAllocateInProportion/the-streamed-token-on-a-1-MiB-document",
			"the streamed token of a document of %d bytes allocates %d bytes in one call; want at most %d", len(markdown), bytes, editCostAllocBound)
	}

	run := strings.Repeat("the untouched run goes on ", (1<<20)/len("the untouched run goes on "))
	longDoc, longFragment := yjsDocument(t, document(paragraphOf(textOf("Short.")), paragraphOf(textOf(run))))
	bytes, allocations = allocatedBytes(func() {
		if _, err := token(longDoc, longFragment, nil, nil); err != nil {
			t.Fatalf("the streamed token of the long text run: %v", err)
		}
	})
	t.Logf("P1 on one short paragraph and an untouched text run of %d bytes: %d bytes, %.0f allocations", len(run), bytes, allocations)
	if bytes > editCostAllocBound {
		t.Errorf("the streamed token of one short paragraph and an untouched run of %d bytes allocates %d bytes in one call; want at most %d", len(run), bytes, editCostAllocBound)
	}

	elements := map[int]uint64{}
	for _, count := range []int{100, 10_000} {
		blocks := make([]*Node, count)
		for index := range blocks {
			blocks[index] = headingOf(1+index%6, fmt.Sprintf("Heading %d", index))
			blocks[index].SetID(fmt.Sprintf("h-%d", index))
		}
		attributed, attributedFragment := yjsDocument(t, document(blocks...))
		bytes, allocations = allocatedBytes(func() {
			if _, err := token(attributed, attributedFragment, nil, nil); err != nil {
				t.Fatalf("the streamed token of %d attributed elements: %v", count, err)
			}
		})
		t.Logf("P1 on %d untouched attributed elements: %d bytes, %.0f allocations", count, bytes, allocations)
		elements[count] = bytes
	}
	if grown := int64(elements[10_000]) - int64(elements[100]); grown > 4<<10 {
		t.Errorf("the streamed token allocates %d bytes more among 10,000 untouched attributed elements than among 100; want at most %d", grown, 4<<10)
	}

	// An orphaned key keeps the quotes unfinished, so the pass walks every run, as a refresh whose
	// anchors reach the document's last block does.
	quoted := map[int]uint64{}
	for _, count := range []int{100, 10_000} {
		blocks := make([]*Node, count)
		for index := range blocks {
			link := MarkAttrs{Core: LinkAttrs{Href: Some(fmt.Sprintf("https://example.com/%d", index)), Title: Null[string]()}}
			blocks[index] = paragraphOf(textOf(fmt.Sprintf("Paragraph %d holds ", index)), &Node{Type: "text", Text: "a link", Marks: []Mark{{Type: "link", Attrs: link}}})
		}
		linked, linkedFragment := markedDocument(t, document(blocks...))
		tree, err := Read(linkedFragment)
		if err != nil {
			t.Fatalf("read the document of %d linked runs: %v", count, err)
		}
		keys := []MarkRef{{Type: "proofComment", ID: "an-orphaned-anchor"}}
		for _, marked := range ListMarks(tree) {
			keys = append(keys, marked.MarkRef)
		}
		bytes, allocations = allocatedBytes(func() { anchorQuotes(linked, linkedFragment, keys) })
		t.Logf("anchor quotes of %d keys among %d untouched linked runs: %d bytes, %.0f allocations", len(keys), count, bytes, allocations)
		quoted[count] = bytes
	}
	if grown := int64(quoted[10_000]) - int64(quoted[100]); grown > 4<<10 {
		t.Errorf("the anchor quotes allocate %d bytes more among 10,000 untouched linked runs than among 100; want at most %d", grown, 4<<10)
	}

	// The quote is one block's own text, found in that block alone, so the pass reads no other.
	// It is taken from a block whose children are all text: the text the finder matches against
	// carries a space where an inline leaf stands (scanQuotes reads one between two text
	// nodes whose ranges do not touch) and TextContent carries none, so no block holding an
	// image, a footnote reference or inline html is quoted by its own TextContent.
	var quote string
	var found int
	for index, block := range million.Children {
		if quote != "" || !isTextblock(block.Type) {
			continue
		}
		text := TextContent(block)
		plain := len(text) > 400
		for _, child := range block.Children {
			plain = plain && child.Type == "text"
		}
		if plain {
			quote, found = text, index
		}
	}
	if quote == "" {
		t.Fatal("the 1 MiB document holds no textblock of more than 400 bytes of text alone to quote")
	}
	if _, err := FindQuote(million, quote, nil, nil); err != nil {
		t.Fatalf("the whole tree does not find the quote of block %d: %v", found, err)
	}
	candidate, _ := allocatedBytes(func() {
		if _, _, err := readBlock(doc, fragment, found); err != nil {
			t.Fatalf("read block %d: %v", found, err)
		}
	})
	var located Range
	bytes, allocations = allocatedBytes(func() {
		if located, err = findQuote(doc, fragment, quote, nil, nil); err != nil {
			t.Fatalf("locate the quote: %v", err)
		}
	})
	t.Logf("P3 locating a quote of %d bytes on the 1 MiB document: %d bytes, %.0f allocations, beside %d bytes to read its candidate block", len(quote), bytes, allocations, candidate)
	if bytes > editCostAllocBound+candidate {
		t.Errorf("locating a quote on a document of %d bytes allocates %d bytes in one call; want at most %d, the bound beyond the %d bytes its candidate block's read allocates", len(markdown), bytes, editCostAllocBound+candidate, candidate)
	}
	// The bare quote, which an edit asks where it tries another locator after a miss: its miss
	// names no nearest block, so it reads no whole document and stays within the bound of any
	// per-block primitive. Its hit is no bound for it: a miss tries every reading of the quote,
	// its markdown parse included, so it allocates a few kilobytes more than a hit.
	bareQuote := headPrimitive[func(doc *crdt.Doc, fragment *crdt.YXmlFragment, quote string, occurrence, near *int) (Range, error)](t, probe, "FindQuoteBare")
	const noQuote = "no text of the generated document holds this quote"
	bareHit, _ := allocatedBytes(func() {
		if _, err := bareQuote(doc, fragment, quote, nil, nil); err != nil {
			t.Fatalf("the bare quote of the 1 MiB document: %v", err)
		}
	})
	bareMiss, allocations := allocatedBytes(func() {
		if _, err := bareQuote(doc, fragment, noQuote, nil, nil); !errors.Is(err, ErrTargetNotFound) {
			t.Fatalf("the bare quote of a quote the 1 MiB document does not hold: %v; want a miss", err)
		}
	})
	dressedMiss, _ := allocatedBytes(func() {
		if _, err := findQuote(doc, fragment, noQuote, nil, nil); !errors.Is(err, ErrTargetNotFound) {
			t.Fatalf("the quote of a quote the 1 MiB document does not hold: %v; want a miss", err)
		}
	})
	t.Logf("P3 missing on the 1 MiB document: %d bytes bare, %.0f allocations, against %d bytes for its hit and %d bytes for the miss that names the nearest blocks", bareMiss, allocations, bareHit, dressedMiss)
	if bareMiss > editCostAllocBound {
		t.Errorf("a bare miss on a document of %d bytes allocates %d bytes in one call; want at most %d, the bound of a per-block primitive (its hit allocates %d)", len(markdown), bareMiss, editCostAllocBound, bareHit)
	}
	bytes, allocations = allocatedBytes(func() {
		first, last, err := rangeBlocks(doc, fragment, located)
		if err != nil || first != found || last != found {
			t.Fatalf("the quote's range spans blocks %d to %d (%v); want block %d", first, last, err, found)
		}
	})
	t.Logf("P3 naming the blocks the quote's range spans on the 1 MiB document: %d bytes, %.0f allocations", bytes, allocations)
	if bytes > editCostAllocBound {
		t.Errorf("naming the blocks a range spans on a document of %d bytes allocates %d bytes in one call; want at most %d", len(markdown), bytes, editCostAllocBound)
	}
	bounds := make([]Range, 0, len(million.Children))
	bytes, allocations = allocatedBytes(func() {
		got, err := blockBounds(doc, fragment, bounds)
		if err != nil || len(got) != len(million.Children) {
			t.Fatalf("the bounds of the 1 MiB document's blocks: %d of %d (%v)", len(got), len(million.Children), err)
		}
	})
	t.Logf("P3 positioning the %d top-level blocks of the 1 MiB document into a slice of their capacity: %d bytes, %.0f allocations", len(million.Children), bytes, allocations)
	if bytes > editCostAllocBound {
		t.Errorf("positioning the top-level blocks of a document of %d bytes allocates %d bytes beside the slice the caller gave; want at most %d", len(markdown), bytes, editCostAllocBound)
	}

	// The same quote and the same bounds over the document a change makes of the 1 MiB one, with
	// the block the quote stands in substituted: the pass streams every other block and holds
	// only the block the change brought, which is the caller's own node.
	substitutedQuote := primitive(t, probe, "SubstitutedQuote", wholeSubstitutedQuote)
	substitutedBounds := primitive(t, probe, "SubstitutedBlockBounds", wholeSubstitutedBlockBounds)
	changed := edited(million.Children[found])
	if changed == nil {
		t.Fatalf("block %d of the 1 MiB document holds no text to edit", found)
	}
	var runs []BlockRun
	if found > 0 {
		runs = append(runs, BlockRun{Edit: BlockKept, Blocks: found})
	}
	runs = append(runs, BlockRun{Edit: BlockChanged, Blocks: 1})
	if rest := len(million.Children) - found - 1; rest > 0 {
		runs = append(runs, BlockRun{Edit: BlockKept, Blocks: rest})
	}
	blocks := []*Node{changed}
	bytes, allocations = allocatedBytes(func() {
		if _, err := substitutedQuote(doc, fragment, runs, blocks, quote, nil, nil); err != nil {
			t.Fatalf("locate the quote on the substituted 1 MiB document: %v", err)
		}
	})
	t.Logf("P3 locating a quote of %d bytes on the 1 MiB document with block %d substituted: %d bytes, %.0f allocations", len(quote), found, bytes, allocations)
	if bytes > editCostAllocBound+candidate {
		t.Errorf("locating a quote on a document of %d bytes with one block substituted allocates %d bytes in one call; want at most %d, the bound beyond the %d bytes its candidate block's read allocates", len(markdown), bytes, editCostAllocBound+candidate, candidate)
	}
	bytes, allocations = allocatedBytes(func() {
		got, err := substitutedBounds(doc, fragment, runs, blocks, bounds)
		if err != nil || len(got) != len(million.Children) {
			t.Fatalf("the bounds of the substituted 1 MiB document's blocks: %d of %d (%v)", len(got), len(million.Children), err)
		}
	})
	t.Logf("P3 positioning the %d top-level blocks of the 1 MiB document with block %d substituted: %d bytes, %.0f allocations", len(million.Children), found, bytes, allocations)
	if bytes > editCostAllocBound {
		t.Errorf("positioning the top-level blocks of a document of %d bytes with one block substituted allocates %d bytes beside the slice the caller gave; want at most %d", len(markdown), bytes, editCostAllocBound)
	}

	// The index scans only the selected block's bytes, so allocation depends on that block
	// rather than the 1 MiB document around it.
	mentionsIn := headPrimitive[func(markdown string, layout *Layout, first, last int, origins text.Origins, resolver mentions.Resolver) ([]text.Located, int, error)](t, probe, "BlockMentionsIn")
	questionsIn := headPrimitive[func(markdown string, layout *Layout, first, last int) ([]QuestionBlock, int)](t, probe, "BlockQuestionBlocksIn")
	origins := text.NewOrigins("https://dispatch.example.com")
	resolver := questionResolver(markdown)
	block := int(layout.ends[found]) - layout.start(found)
	bytes, allocations = allocatedBytes(func() {
		if _, scanned, err := mentionsIn(markdown, layout, found, found, origins, resolver); err != nil || scanned != found {
			t.Fatalf("the mentions of block %d of the 1 MiB document: read up to block %d (%v)", found, scanned, err)
		}
	})
	t.Logf("the index's mentions of block %d of the 1 MiB document, %d bytes of markdown: %d bytes, %.0f allocations", found, block, bytes, allocations)
	if bytes > editCostAllocBound {
		t.Errorf("the mentions of one block of %d bytes in a document of %d bytes allocate %d bytes in one call; want at most %d", block, len(markdown), bytes, editCostAllocBound)
	}
	bytes, allocations = allocatedBytes(func() {
		if _, scanned := questionsIn(markdown, layout, found, found); scanned != found {
			t.Fatalf("the question blocks of block %d of the 1 MiB document: read up to block %d", found, scanned)
		}
	})
	t.Logf("the index's question blocks of block %d of the 1 MiB document: %d bytes, %.0f allocations", found, bytes, allocations)
	if bytes > editCostAllocBound {
		t.Errorf("the question blocks of one block of %d bytes in a document of %d bytes allocate %d bytes in one call; want at most %d", block, len(markdown), bytes, editCostAllocBound)
	}

	// The census reads all block ids but no document text. Its bound allows 48 bytes per id
	// for string headers, the lookup table and chunk slack, and 16 bytes per top-level block
	// for ends and repair indexes. The probe copies no map out of the census, excluding the
	// caller's own collection cost.
	censusSize := headPrimitive[func(doc *crdt.Doc, fragment *crdt.YXmlFragment) (int, int, int, error)](t, probe, "BlockIDCensusSize")
	topBlocks := len(million.Children)
	censusIDs := 0
	Walk(million, func(node *Node) bool {
		if node.Type != "doc" && !isInlineNodeType(node.Type) {
			if id := node.ID(); id != "" {
				censusIDs++
			}
		}
		return true
	})
	censusBound := uint64(editCostAllocBound + 48*censusIDs + 16*topBlocks)
	bytes, allocations = allocatedBytes(func() {
		ids, blocks, _, err := censusSize(doc, fragment)
		if err != nil || ids != censusIDs || blocks != topBlocks {
			t.Fatalf("the census of the 1 MiB document holds %d ids of %d and %d blocks of %d (%v)", ids, censusIDs, blocks, topBlocks, err)
		}
	})
	t.Logf("the block-id census of the 1 MiB document, %d top-level blocks and %d block ids: %d bytes, %.0f allocations", topBlocks, censusIDs, bytes, allocations)
	if bytes > censusBound {
		t.Errorf("the census of a document of %d bytes and %d block ids allocates %d bytes in one call; want at most %d", len(markdown), censusIDs, bytes, censusBound)
	}

	// The change from the live document to a sparse one reads each top-level block's live index
	// and nothing under it, so it allocates its own runs and the blocks the change brought.
	sparseDocument := headPrimitive[func(bounds []Range) (any, error)](t, probe, "SparseDocument")
	fillStandIn := headPrimitive[func(sparse any, index int, block *Node) error](t, probe, "SparseFill")
	splicing := headPrimitive[func(sparse any, index, deleted int, blocks []*Node) any](t, probe, "SparseSplicing")
	sparseRuns := headPrimitive[func(sparse any, liveBlocks int) ([]BlockRun, []*Node)](t, probe, "SparseRuns")
	sparseBounds, err := blockBounds(doc, fragment, make([]Range, 0, topBlocks))
	if err != nil {
		t.Fatalf("the bounds of the 1 MiB document's blocks: %v", err)
	}
	live, err := sparseDocument(sparseBounds)
	if err != nil {
		t.Fatalf("the sparse document of the 1 MiB document: %v", err)
	}
	read, _, err := readBlock(doc, fragment, found)
	if err != nil {
		t.Fatalf("read block %d: %v", found, err)
	}
	if err := fillStandIn(live, found, read); err != nil {
		t.Fatalf("fill block %d: %v", found, err)
	}
	sparse := splicing(live, found, 1, []*Node{edited(read)})
	bytes, allocations = allocatedBytes(func() {
		if runs, _ := sparseRuns(sparse, topBlocks); len(runs) == 0 {
			t.Fatal("the change of the 1 MiB document's sparse document reads as no run")
		}
	})
	t.Logf("the change of the 1 MiB document's sparse document, %d top-level blocks: %d bytes, %.0f allocations", topBlocks, bytes, allocations)
	if bytes > editCostAllocBound {
		t.Errorf("reading the change of a sparse document of %d blocks allocates %d bytes in one call; want at most %d", topBlocks, bytes, editCostAllocBound)
	}

	// The marks the pass reads beside its token cost it nothing beyond the token itself: they are
	// read where the stream already reads them, and nothing is copied for the visitor.
	markCount := headPrimitive[func(doc *crdt.Doc, fragment *crdt.YXmlFragment, touched []int, blocks []*Node) (int, string, error)](t, probe, "StreamedMarkCount")
	var marks int
	withMarks, _ := allocatedBytes(func() {
		var err error
		if marks, _, err = markCount(doc, fragment, nil, nil); err != nil {
			t.Fatalf("the streamed marks of the 1 MiB document: %v", err)
		}
	})
	withoutMarks, _ := allocatedBytes(func() {
		if _, err := token(doc, fragment, nil, nil); err != nil {
			t.Fatalf("the streamed token of the 1 MiB document: %v", err)
		}
	})
	t.Logf("P1 over the 1 MiB document with a mark visitor: %d bytes for %d marks, against %d bytes without one", withMarks, marks, withoutMarks)
	if grown := int64(withMarks) - int64(withoutMarks); grown > 4<<10 {
		t.Errorf("the pass with a mark visitor allocates %d bytes more than the pass without one; want at most %d", grown, 4<<10)
	}

	// The approval-carry helpers select block records from the layout. SpliceSum hashes the
	// splice's bytes without returning a markdown string, saving that string's allocation
	// compared with AgentSplice followed by hashing.
	askAttributeBlocks := headPrimitive[func(layout *Layout, names []string) ([]int, bool)](t, probe, "AskAttributeBlocks")
	markedCheckBlocks := headPrimitive[func(layout *Layout) []int](t, probe, "MarkedCheckBlocks")
	spliceSum := headPrimitive[func(markdown string, offsets []BlockOffset, layout *Layout, runs []BlockRun, read func(index int) (*Node, error)) ([32]byte, bool, string)](t, probe, "SpliceSum")
	agentSplice := primitive(t, probe, "AgentSplice", wholeAgentSplice)
	server := askServerAttributes(t)
	asks, marked := 0, 0
	bytes, allocations = allocatedBytes(func() {
		held, ok := askAttributeBlocks(layout, server)
		if !ok {
			t.Fatal("the layout cannot say which blocks hold an ask block carrying a server attribute")
		}
		asks, marked = len(held), len(markedCheckBlocks(layout))
	})
	t.Logf("the carry's blocks of the 1 MiB document, %d holding a server-owned ask attribute and %d a marked check: %d bytes, %.0f allocations", asks, marked, bytes, allocations)
	if bytes > editCostAllocBound {
		t.Errorf("naming the carry's blocks of a document of %d bytes allocates %d bytes in one call; want at most %d", len(markdown), bytes, editCostAllocBound)
	}
	if asks == 0 {
		t.Error("the 1 MiB document holds no ask block carrying a server-owned attribute, so the row measures nothing")
	}
	// The 1 MiB document holds text the renderer writes as it stands - an html node among its
	// inline nodes - which an agent edit's splice declines (VerbatimTextCause), so the sum is
	// measured over the blocks of it that hold none, about as many bytes.
	verbatim := headPrimitive[func(block *Node, first bool) string](t, probe, "VerbatimTextCause")
	spliceable := &Node{Type: "doc"}
	for _, block := range million.Children {
		if verbatim(block, len(spliceable.Children) == 0) == "" {
			spliceable.Children = append(spliceable.Children, block)
		}
	}
	spliceMarkdown, _, spliceLayout, err := RenderWithLayout(spliceable)
	if err != nil {
		t.Fatalf("render the 1 MiB document's spliceable blocks: %v", err)
	}
	measureRendering(t, editCostRendering{markdown: spliceMarkdown, layout: spliceLayout}, spliceable)
	at, spliceChanged := -1, (*Node)(nil)
	for index, block := range spliceable.Children {
		if spliceChanged = edited(block); spliceChanged != nil {
			at = index
			break
		}
	}
	if at < 0 {
		t.Fatal("no spliceable block of the 1 MiB document holds text to edit")
	}
	spliceRuns := []BlockRun{}
	if at > 0 {
		spliceRuns = append(spliceRuns, BlockRun{Edit: BlockKept, Blocks: at})
	}
	spliceRuns = append(spliceRuns, BlockRun{Edit: BlockChanged, Blocks: 1})
	if rest := len(spliceable.Children) - at - 1; rest > 0 {
		spliceRuns = append(spliceRuns, BlockRun{Edit: BlockKept, Blocks: rest})
	}
	spliceRead := func(index int) (*Node, error) {
		if index == at {
			return spliceChanged, nil
		}
		return spliceable.Children[index], nil
	}
	var splicedSum, wholeSum [32]byte
	splicedBytes, allocations := allocatedBytes(func() {
		var ok bool
		var cause string
		if splicedSum, ok, cause = spliceSum(spliceMarkdown, nil, spliceLayout, spliceRuns, spliceRead); !ok {
			t.Fatalf("the sum of the 1 MiB document's splice declined: %s", cause)
		}
	})
	wholeBytes, _ := allocatedBytes(func() {
		written, _, _, ok, cause, _ := agentSplice(spliceMarkdown, nil, spliceLayout, spliceRuns, spliceRead)
		if !ok {
			t.Fatalf("the splice of the 1 MiB document declined: %s", cause)
		}
		wholeSum = sha256.Sum256([]byte(written))
	})
	if splicedSum != wholeSum {
		t.Errorf("the splice's sum is %x; sha256 of its markdown %x", splicedSum, wholeSum)
	}
	t.Logf("the sum of a splice of %d bytes: %d bytes, %.0f allocations, against %d bytes to splice it and sum its markdown", len(spliceMarkdown), splicedBytes, allocations, wholeBytes)
	if want := int64(wholeBytes) - int64(len(spliceMarkdown)); int64(splicedBytes) > want {
		t.Errorf("summing the splice of a document of %d bytes allocates %d bytes in one call; want at most %d, the splice's own bytes less one copy of the document", len(spliceMarkdown), splicedBytes, want)
	}
}
