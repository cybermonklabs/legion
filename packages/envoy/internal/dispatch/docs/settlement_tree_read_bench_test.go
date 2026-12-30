package docs

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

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
				if _, err := stateTreeSource(state, new(*versionState)); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/tree", func(b *testing.B) {
			benchmarkRendering(b, service, "bench", live)
			b.ReportAllocs()
			for b.Loop() {
				if _, _, _, err := service.treePointSource("bench", live, new(*versionState)); err != nil {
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
