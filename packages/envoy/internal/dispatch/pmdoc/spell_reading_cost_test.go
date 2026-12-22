package pmdoc

import (
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/alonetest"
)

// Offset normalization must not copy every prefix after the first carriage return: the final
// read-back maps each rendered block into the write reader's line-fed input.
//
//nolint:paralleltest // its run alone reads the process's TotalAlloc (runtime.ReadMemStats), which a test beside it would add its allocations to.
func TestReadBackNormalizesEightThousandBlockOffsetsInLinearSpace(t *testing.T) {
	const child = "PMDOC_LINE_FEED_RANGES_ALONE"
	if !alonetest.Child(child) {
		alonetest.Run(t, child, 2)
		return
	}
	const raw = "a\r\nb\rc\r\nπ\n"
	const fed = "a\nb\nc\nπ\n"
	for _, count := range []int{2_000, 8_000} {
		markdown := strings.Repeat(raw+"\n\n", count)
		tops := make([]topRange, count)
		for index := range tops {
			from := index * (len(raw) + 2)
			tops[index] = topRange{from, from + len(raw)}
		}
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		moved := lineFeedRanges(markdown, tops)
		runtime.ReadMemStats(&after)
		for index, top := range moved {
			from := index * (len(fed) + 2)
			if want := (topRange{from, from + len(fed)}); top != want {
				t.Fatalf("block %d of %d maps to %+v, want %+v", index, count, top, want)
			}
		}
		allocated := after.TotalAlloc - before.TotalAlloc
		alonetest.Measured(t, "%d blocks in %d bytes: %d allocated bytes", count, len(markdown), allocated)
		if limit := uint64(4*len(markdown) + 64*count); allocated > limit {
			t.Fatalf("normalizing %d blocks allocates %d bytes, want at most %d", count, allocated, limit)
		}
	}
}
