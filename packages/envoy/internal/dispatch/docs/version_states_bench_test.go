package docs

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// BenchmarkVersionStateWrite measures what a version write adds to record its state
// (storeVersionState), on a document of 100 KiB and of 1 MiB of prose: the state read inside a
// speculation on the document, as an agent edit's version reads it (writeVersionState), and the
// row's encoded blocks. It reports the row's bytes (row-bytes) beside the allocation.
func BenchmarkVersionStateWrite(b *testing.B) {
	for _, size := range []int{100 << 10, 1 << 20} {
		b.Run(fmt.Sprintf("bytes=%d", size), func(b *testing.B) {
			tree, err := parseInput(proseMarkdown(b, size))
			if err != nil {
				b.Fatalf("parse the fixture: %v", err)
			}
			doc, err := documentOfTree(pmdoc.CurrentSchemaContext(), tree, nil, nil)
			if err != nil {
				b.Fatalf("write the fixture: %v", err)
			}
			rendering, err := layoutRenderingOf(tree)
			if err != nil {
				b.Fatalf("render the fixture: %v", err)
			}
			client := crdt.NewClientID()
			var state *versionState
			rowBytes := 0
			b.ReportAllocs()
			for b.Loop() {
				if _, err := doc.Speculate(client, nil, func(txn *crdt.Transaction) error {
					state = versionStateIn(txn)
					return nil
				}); err != nil {
					b.Fatalf("speculate: %v", err)
				}
				blocks, held := rendering.layout.VersionBlocks(rendering.markdown)
				if !held {
					b.Fatal("the fixture's layout records no blocks")
				}
				ends, spreads, _ := blocks.Encode()
				rowBytes = len(state.stateVector) + len(state.deleteSet) + len(ends) + len(spreads) + 2
			}
			b.ReportMetric(float64(rowBytes), "row-bytes")
			b.ReportMetric(float64(len(rendering.markdown)), "markdown-bytes")
		})
	}
}
