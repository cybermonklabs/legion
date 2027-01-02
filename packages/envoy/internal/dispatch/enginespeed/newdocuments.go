package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// measureNew times what the upload of a new document takes: both readers read its whole text, write
// it and read it back. Each call has a document of its own.
func measureNew(engine *mdengine.Engine, start, count int) {
	w := &writer{random: rand.New(rand.NewPCG(10564, uint64(700+start))), plan: true}
	readers := []reader{engineReader{engine}, goReader{}}
	for _, size := range []int{7 << 10, 68 << 10, 308 << 10, 1<<20 - 2048} {
		times := make([][]time.Duration, len(readers))
		bytes, unlike := 0, 0
		for call := range count {
			text, _ := documentAround(w.paragraph(1000), size, w)
			bytes += len(text)
			blocks := make([]int, len(readers))
			for turn := range readers {
				index := (call + turn) % len(readers)
				began := time.Now()
				got := readers[index].read(text, newClock())
				times[index] = append(times[index], time.Since(began))
				check(got.err)
				blocks[index] = len(got.blocks)
			}
			if blocks[0] != blocks[1] {
				unlike++
			}
		}
		for index, one := range readers {
			slices.Sort(times[index])
			fmt.Printf("NEW start=%d bytes=%d arm=%s calls=%d p50=%.1f p95=%.1f max=%.1f other_number_of_blocks=%d\n", start, bytes/count, one.name(),
				count, ms(percentile(times[index], 50)), ms(percentile(times[index], 95)), ms(times[index][count-1]), unlike)
		}
	}
}
