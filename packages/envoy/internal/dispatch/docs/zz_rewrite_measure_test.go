package docs

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestZZRewriteMeasure(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	var text strings.Builder
	for part := 0; text.Len() < 905_000; part++ {
		fmt.Fprintf(&text, "Part %d: %s\n\n", part, strings.Repeat("The harbour crew checks the ferry timetable. ", 4))
	}
	seedServiceText(t, service, artifactID, text.String())
	tree := liveTree(t, service, artifactID)
	markdown, _ := renderTree(tree)
	for _, runs := range []int{2048, 18} {
		edits := make([]BlockEdit, runs)
		for run := range runs {
			edits[run] = BlockEdit{Block: tree.Children[2*run].ID(), After: fmt.Sprintf("Part %d, checked again.", 2*run)}
		}
		runtime.GC()
		var before runtime.MemStats
		runtime.ReadMemStats(&before)
		var (
			peak  uint64
			guard sync.Mutex
			done  = make(chan struct{})
			wg    sync.WaitGroup
		)
		wg.Go(func() {
			for {
				var now runtime.MemStats
				runtime.ReadMemStats(&now)
				guard.Lock()
				peak = max(peak, now.HeapInuse)
				guard.Unlock()
				select {
				case <-done:
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		})
		start := time.Now()
		_, err := service.RewriteBlocks(context.Background(), artifactID, edits)
		took := time.Since(start)
		close(done)
		wg.Wait()
		var after runtime.MemStats
		runtime.ReadMemStats(&after)
		t.Logf("ZZ document %d bytes, %d blocks, %d places: took %s, allocated %d MiB, heap in use at most %d MiB (%d MiB before), err=%v",
			len(markdown), len(tree.Children), runs, took.Round(time.Millisecond), (after.TotalAlloc-before.TotalAlloc)>>20, peak>>20, before.HeapInuse>>20, err)
	}
}
