//go:build !race

package pmdoc

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// The allocation measures of INFRA-7453's plan, section 9: a per-block primitive allocates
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

// TestThePrimitivesAllocateInProportion holds P1 and P3 to the bytes one call of theirs may
// allocate: the streamed token of a 1 MiB document and of one untouched text run of about 1 MiB
// within 64 KiB, the token of 100 and of 10,000 untouched attributed elements within 4 KiB of each
// other, and a quote located on the 1 MiB document within 64 KiB beyond the read of the block it
// is found in. At the base, where the whole computation stands in for each primitive and reads the
// whole document, the first row fails through the EDITCOST-EXPECTED marker.
func TestThePrimitivesAllocateInProportion(t *testing.T) {
	// Not parallel: it measures what the whole process allocates (runtime.MemStats.TotalAlloc
	// and testing.AllocsPerRun).
	probe := editCostProbe(t)
	token := primitive(t, probe, "StreamedToken", wholeStreamedToken)
	readBlock := primitive(t, probe, "ReadBlockInTransaction", wholeReadBlockInTransaction)
	findQuote := primitive(t, probe, "FindQuote", wholeFindQuote)
	rangeBlocks := primitive(t, probe, "RangeBlocks", wholeRangeBlocks)
	blockBounds := primitive(t, probe, "BlockBounds", wholeBlockBounds)

	million := generatedDocument(t, 1<<20)
	markdown, err := Render(million)
	if err != nil {
		t.Fatalf("render the 1 MiB document: %v", err)
	}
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
			blocks[index].Attrs[BlockIDAttr] = fmt.Sprintf("h-%d", index)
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

	// The quote is one block's own text, found in that block alone, so the pass reads no other.
	// It is taken from a block whose children are all text: the text the finder matches against
	// carries a space where an inline leaf stands (buildFlattenedText writes one between two text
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
}
