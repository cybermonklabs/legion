//go:build !race

package pmdoc

import (
	"crypto/sha256"
	"runtime"
	"testing"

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

// TestThePrimitivesAllocateInProportion bounds the per-block reads of a 1 MiB document: the
// mentions and the question blocks of one block within 64 KiB, the change from the live document
// to a sparse one within 64 KiB, the blocks the approval carry selects within 64 KiB, and the sum
// of a splice within the splice's own bytes less one copy of the document.
func TestThePrimitivesAllocateInProportion(t *testing.T) {
	// Not parallel: it measures what the whole process allocates (runtime.MemStats.TotalAlloc
	// and testing.AllocsPerRun).
	probe := editCostProbe(t)

	million := generatedDocument(t, 1<<20)
	markdown, _, layout, err := RenderWithLayout(million)
	if err != nil {
		t.Fatalf("render the 1 MiB document: %v", err)
	}
	measureRendering(t, editCostRendering{markdown: markdown, layout: layout}, million)

	// The measured block is one whose children are all text and hold more than 400 bytes, so
	// its own bytes are a small part of the document around it.
	found := -1
	for index, block := range million.Children {
		if found >= 0 || !isTextblock(block.Type) {
			continue
		}
		plain := len(TextContent(block)) > 400
		for _, child := range block.Children {
			plain = plain && child.Type == "text"
		}
		if plain {
			found = index
		}
	}
	if found < 0 {
		t.Fatal("the 1 MiB document holds no textblock of more than 400 bytes of text alone")
	}

	// The index scans only the selected block's bytes, so allocation depends on that block
	// rather than the 1 MiB document around it.
	mentionsIn := headPrimitive[func(markdown string, layout *Layout, first, last int, origins text.Origins, resolver mentions.Resolver) ([]text.Located, int, error)](t, probe, "BlockMentionsIn")
	questionsIn := headPrimitive[func(markdown string, layout *Layout, first, last int) ([]QuestionBlock, int)](t, probe, "BlockQuestionBlocksIn")
	origins := text.NewOrigins("https://dispatch.example.com")
	resolver := questionResolver(markdown)
	block := int(layout.ends[found]) - layout.start(found)
	bytes, allocations := allocatedBytes(func() {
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

	// The change from the live document to a sparse one reads each top-level block's live index
	// and nothing under it, so it allocates its own runs and the blocks the change brought.
	standIn := headPrimitive[func(index, size int) *Node](t, probe, "SparseStandIn")
	fillStandIn := headPrimitive[func(standIn, block *Node) error](t, probe, "SparseFill")
	sparseRuns := headPrimitive[func(doc *Node, liveBlocks int) ([]BlockRun, []*Node)](t, probe, "SparseRuns")
	topBlocks := len(million.Children)
	sparse := &Node{Type: "doc", Children: make([]*Node, topBlocks)}
	for index, child := range million.Children {
		sparse.Children[index] = standIn(index, nodeSize(child))
	}
	if err := fillStandIn(sparse.Children[found], cloneNode(million.Children[found])); err != nil {
		t.Fatalf("fill block %d: %v", found, err)
	}
	sparse.Children[found] = edited(sparse.Children[found])
	bytes, allocations = allocatedBytes(func() {
		if runs, _ := sparseRuns(sparse, topBlocks); len(runs) == 0 {
			t.Fatal("the change of the 1 MiB document's sparse document reads as no run")
		}
	})
	t.Logf("the change of the 1 MiB document's sparse document, %d top-level blocks: %d bytes, %.0f allocations", topBlocks, bytes, allocations)
	if bytes > editCostAllocBound {
		t.Errorf("reading the change of a sparse document of %d blocks allocates %d bytes in one call; want at most %d", topBlocks, bytes, editCostAllocBound)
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
