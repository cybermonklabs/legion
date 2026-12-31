//go:build testhooks

package docs

import (
	"runtime"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func liveHeapBytes() int64 {
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return int64(stats.HeapAlloc)
}

func BenchmarkEscapeDecisionsOfTheTypingDocument(b *testing.B) {
	tree, _ := typingDocumentTree(b)
	b.Run("uncached", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := pmdoc.RenderWithBlockOffsetsUncached(tree); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("cold", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := pmdoc.NewEscapeDecisionsForTest().RenderWithBlockOffsets(tree); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("warm", func(b *testing.B) {
		decisions := pmdoc.NewEscapeDecisionsForTest()
		before := liveHeapBytes()
		if _, _, err := decisions.RenderWithBlockOffsets(tree); err != nil {
			b.Fatal(err)
		}
		rose := liveHeapBytes() - before
		charged, held := decisions.Held()
		b.ReportAllocs()
		for b.Loop() {
			if _, _, err := decisions.RenderWithBlockOffsets(tree); err != nil {
				b.Fatal(err)
			}
		}
		b.ReportMetric(float64(held), "decisions")
		b.ReportMetric(float64(charged), "charged-bytes")
		b.ReportMetric(float64(rose), "heap-rise-bytes")
	})
}
