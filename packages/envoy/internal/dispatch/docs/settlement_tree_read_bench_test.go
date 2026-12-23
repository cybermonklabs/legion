package docs

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// BenchmarkSettlementTreeRead measures a settlement's read of a resident room both ways on the
// documents BenchmarkLiveDocumentRead reads: state, the room's state encoded inside a live-document
// read and decoded into a document of its own to read one tree from (stateTree), and tree, the
// read that walks the live document inside that same read (Service.treePoint,
// pmdoc.ReadOwnedInView). lock/state and lock/tree are what each holds the live document's read
// lock for: the encode against the walk.
//
// A document is a spec's markdown with 2,000 keystrokes typed and deleted across it
// (benchmarkLiveDocument). 200 KiB is about as large as that generator goes: markdown making
// more than 65,536 elements is refused (pmdoc.ErrTooManyElements), which that generator passes
// around 237 KiB.
func BenchmarkSettlementTreeRead(b *testing.B) {
	for _, size := range []int{51 << 10, 200 << 10} {
		live := benchmarkLiveDocument(b, size)
		name := fmt.Sprintf("%dKiB", size>>10)
		service := &Service{}
		b.Run(name+"/state", func(b *testing.B) {
			benchmarkRendering(b, service, "bench", live)
			b.ReportAllocs()
			for b.Loop() {
				var state []byte
				if _, _, _, err := service.atPoint("bench", live, func(_ roomPoint, view *crdt.ApplyView) {
					state = view.EncodeStateAsUpdateV1()
				}); err != nil {
					b.Fatal(err)
				}
				if _, _, err := stateTree(state); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/tree", func(b *testing.B) {
			benchmarkRendering(b, service, "bench", live)
			b.ReportAllocs()
			for b.Loop() {
				if _, _, _, _, err := service.treePoint("bench", live); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/lock/state", func(b *testing.B) {
			benchmarkRendering(b, service, "bench", live)
			b.ReportAllocs()
			for b.Loop() {
				live.View(func(view *crdt.ApplyView) {
					view.EncodeStateAsUpdateV1()
				})
			}
		})
		b.Run(name+"/lock/tree", func(b *testing.B) {
			rendering := benchmarkRendering(b, service, "bench", live)
			fragment := rendering.fragment
			b.ReportAllocs()
			for b.Loop() {
				var err error
				live.View(func(view *crdt.ApplyView) {
					_, err = pmdoc.ReadOwnedInView(view, fragment)
				})
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
