//go:build testhooks

package docs

import (
	"fmt"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// BenchmarkWriteFork measures a live write's fork of a resident room both ways on the documents
// BenchmarkLiveDocumentRead reads: state, the room's state encoded inside a live-document read and
// decoded into the write's own document (buildFork), and clone, the fork cloned inside that same
// live-document read (Service.forkPoint, ApplyView.Clone). lock/state and lock/clone are what each
// holds the live document's read lock for: the encode against the clone.
//
// A document is a spec's markdown with 2,000 keystrokes typed and deleted across it
// (benchmarkLiveDocument), at the two sizes BenchmarkSettlementTreeRead uses.
func BenchmarkWriteFork(b *testing.B) {
	for _, size := range []int{51 << 10, 200 << 10} {
		live := benchmarkLiveDocument(b, size)
		name := fmt.Sprintf("%dKiB", size>>10)
		service := &Service{}
		options := forkOptions(forkWriteClient)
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
				if _, err := buildFork(forkWriteClient, state); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(name+"/clone", func(b *testing.B) {
			benchmarkRendering(b, service, "bench", live)
			b.ReportAllocs()
			for b.Loop() {
				var fork *crdt.Doc
				if _, _, _, err := service.atPoint("bench", live, func(_ roomPoint, view *crdt.ApplyView) {
					fork = view.Clone(options...)
				}); err != nil {
					b.Fatal(err)
				}
				if fork == nil {
					b.Fatal("the room produced no clone")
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
		b.Run(name+"/lock/clone", func(b *testing.B) {
			benchmarkRendering(b, service, "bench", live)
			b.ReportAllocs()
			for b.Loop() {
				live.View(func(view *crdt.ApplyView) {
					view.Clone(options...)
				})
			}
		})
	}
}
