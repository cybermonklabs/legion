package pmdoc

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/heavybodies"
)

// TestParseForWriteRefusesDeeplyNestedBareDirectivesQuickly checks two bodies: unclosed
// directive openers followed by a long line, and directive openers followed by closers. The
// parser must refuse the bare directive on each full body and at every size its engine cost leaf
// reads (nestedDirectiveShapes). The refusal runs in the engine, so the leaves hold its growth to
// the engine cost verdict (runEngineCostRow), and at each leaf's two recorded sizes its CPU time
// on the thread that runs it (cputest.MeasureThread), the least of three samples, stays under the
// adapter's CPU limit.
func TestParseForWriteRefusesDeeplyNestedBareDirectivesQuickly(t *testing.T) {
	for _, directive := range heavybodies.NestedDirectives() {
		if _, err := ParseForWrite(directive.Markdown, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), malformedDirectiveReason) {
			t.Fatalf("%s at %d bytes: %v, want the refusal of a malformed directive", directive.Name, len(directive.Markdown), err)
		}
	}
	for _, leaf := range nestedDirectiveShapes() {
		for _, openers := range leaf.sizes {
			_, characters, run := leaf.prepare(t, openers)
			var least time.Duration
			for sample := range 3 {
				cpu := cputest.MeasureThread(func(runs int) func() {
					return func() {
						for range runs {
							if capped := run().capped; capped != nil {
								t.Fatalf("%s at %d openers: %v, want the refusal of a malformed directive", leaf.name, openers, capped)
							}
						}
					}
				})
				t.Logf("%s: %d openers (%d bytes), sample %d: CPU %v", leaf.name, openers, characters, sample+1, cpu)
				if sample == 0 || cpu < least {
					least = cpu
				}
			}
			if least >= mdengine.DefaultCPULimit {
				t.Errorf("%s: %d openers took %v of CPU, past the adapter's limit of %v", leaf.name, openers, least, mdengine.DefaultCPULimit)
			}
		}
	}
	runEngineCostRow(t)
}

// nestedDirectiveShapes holds the write's parse of each nested bare-directive body. A leaf records
// its body's openers and an eighth of them, and the first body's leaf takes an eighth of its 2,000
// openers as its whole. Every run must be refused for its malformed directive.
func nestedDirectiveShapes() []countedShape {
	var leaves []countedShape
	for _, directive := range heavybodies.NestedDirectives() {
		whole := directive.Openers
		if directive.ID == "directive-openers-then-long-line" {
			whole /= 8
		}
		leaf := linearShape(directive.Name, "ParseForWrite", "opener")
		leaf.sizes = [2]int{whole / growthStep, whole}
		name := leaf.name
		leaf.prepare = func(t *testing.T, openers int) (int, int, func() countedResult) {
			body := directive.Body(openers)
			return openers, len(body), func() countedResult {
				_, err := ParseForWrite(body, nil)
				return expectVerdict(t, name, malformedDirectiveReason, len(body), err)
			}
		}
		leaves = append(leaves, leaf)
	}
	return leaves
}

// A document write reads 32 typed blocks nested inside one another. The blocks are closed with
// fences that shorten inwards (nestedCallouts), since a closing fence closes the outermost block
// it satisfies.
func TestParseForWriteReads32NestedTypedBlocks(t *testing.T) {
	t.Parallel()
	doc, err := ParseForWrite(nestedCallouts(expectedMaxTypedNesting), nil)
	if err != nil {
		t.Fatalf("%d nested callouts: %v, want them read", expectedMaxTypedNesting, err)
	}
	if depth := typedDepth(doc); depth != expectedMaxTypedNesting {
		t.Fatalf("%d nested callouts read %d deep, want %d", expectedMaxTypedNesting, depth, expectedMaxTypedNesting)
	}
}

// A document write refuses a 33rd typed block nested inside 32, at its opening line, as the
// browser's default mode does; the read-only engine draws that opener as text.
func TestParseForWriteRefusesA33rdNestedTypedBlock(t *testing.T) {
	t.Parallel()
	_, err := ParseForWrite(nestedCallouts(expectedMaxTypedNesting+1), nil)
	refusal := fmt.Sprintf("line %d opens a typed block inside %d typed blocks; a document nests at most %d typed blocks",
		expectedMaxTypedNesting+1, expectedMaxTypedNesting, expectedMaxTypedNesting)
	if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("%d nested callouts: %v, want ErrSchema saying %q", expectedMaxTypedNesting+1, err, refusal)
	}
}

// The corpus's 33 nested typed blocks are refused by every reader of caller markdown at the 33rd
// opener's line.
func TestCorpusOf33NestedTypedBlocksIsRefused(t *testing.T) {
	t.Parallel()
	markdown, err := os.ReadFile("testdata/corpus-errors/typed-blocks-nested-33-deep.md")
	if err != nil {
		t.Fatalf("read 33 nested typed blocks corpus: %v", err)
	}
	refusal := fmt.Sprintf("line %d opens a typed block inside %d typed blocks; a document nests at most %d typed blocks",
		expectedMaxTypedNesting+1, expectedMaxTypedNesting, expectedMaxTypedNesting)
	for _, reader := range blockMarkdownReaders() {
		if _, err := reader.parse(string(markdown)); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), refusal) {
			t.Errorf("%s of 33 nested typed blocks: %v, want ErrSchema saying %q", reader.name, err, refusal)
		}
	}
}

// A tree whose typed blocks nest one past the bound, as a write can leave one by landing a typed
// block inside 32 others, is refused on read-back for how deeply its typed blocks nest, not for a
// line of a rendering nobody wrote.
func TestReadBackRefusalNamesTheTypedBlockNesting(t *testing.T) {
	t.Parallel()
	doc, err := ParseForWrite(nestedCallouts(expectedMaxTypedNesting), nil)
	if err != nil {
		t.Fatalf("%d nested callouts: %v", expectedMaxTypedNesting, err)
	}
	block := &Node{Type: "callout", Attrs: Attrs{BlockID: Some("outer"), Block: BlockValues{"kind": "note", "title": "T"}}, Children: doc.Children}
	refusal := fmt.Sprintf("the result nests %d typed blocks inside one another; a document nests at most %d typed blocks",
		expectedMaxTypedNesting+1, expectedMaxTypedNesting)
	back := ReadBackBlock(block)
	for name, verdict := range map[string]error{"Read": back.Read, "Shape": back.Shape} {
		if !errors.Is(verdict, ErrSchema) || !strings.Contains(verdict.Error(), refusal) {
			t.Errorf("the read-back's %s of %d nested callouts: %v, want ErrSchema saying %q", name, expectedMaxTypedNesting+1, verdict, refusal)
		}
	}
}

// typedDepth is how many callouts stand inside one another on node's deepest path.
func typedDepth(node *Node) int {
	deepest := 0
	for _, child := range node.Children {
		deepest = max(deepest, typedDepth(child))
	}
	if node.Type == "callout" {
		return deepest + 1
	}
	return deepest
}
