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
// parser must refuse the bare directive at both sizes, an eighth of the openers and all of them
// (an eighth of the first body's 2,000), and on each full body. The read runs in the engine, so
// its CPU time is measured on the thread that runs it (cputest.MeasureThread), the least of three
// samples at each size: the larger size costs at most its size ratio times 1.25 of the smaller,
// and neither passes the adapter's CPU limit.
func TestParseForWriteRefusesDeeplyNestedBareDirectivesQuickly(t *testing.T) {
	t.Parallel()
	for _, directive := range heavybodies.NestedDirectives() {
		t.Run(directive.Name, func(t *testing.T) {
			refused := func(body string) {
				if _, err := ParseForWrite(body, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), malformedDirectiveReason) {
					t.Fatalf("%s at %d bytes: %v, want the refusal of a malformed directive", directive.Name, len(body), err)
				}
			}
			refused(directive.Markdown)
			whole := directive.Openers
			if directive.ID == "directive-openers-then-long-line" {
				whole /= 8
			}
			sizes := [2]int{whole / growthStep, whole}
			var least [2]time.Duration
			for side, openers := range sizes {
				body := directive.Body(openers)
				for sample := range 3 {
					cpu := cputest.MeasureThread(func(runs int) func() {
						return func() {
							for range runs {
								refused(body)
							}
						}
					})
					t.Logf("%d openers (%d bytes), sample %d: CPU %v", openers, len(body), sample+1, cpu)
					if sample == 0 || cpu < least[side] {
						least[side] = cpu
					}
				}
				if least[side] >= mdengine.DefaultCPULimit {
					t.Errorf("%d openers took %v of CPU, past the adapter's limit of %v", openers, least[side], mdengine.DefaultCPULimit)
				}
			}
			ratio := float64(sizes[1]) / float64(sizes[0])
			if growth := float64(least[1]) / float64(least[0]); growth > ratio*1.25 {
				t.Errorf("%d -> %d openers: CPU %v -> %v grows %.2fx, at most %.2fx (the size ratio times 1.25)",
					sizes[0], sizes[1], least[0], least[1], growth, ratio*1.25)
			}
		})
	}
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
