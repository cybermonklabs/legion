package runner

import (
	"context"
	"sync"
	"sync/atomic"
)

// runCheckPool collects results in declaration order, not completion order.
// Interruption leaves queued work alone; a model deadline still records its rows.
func runCheckPool[T any](ctx context.Context, jobs, workers, tasks int, run func(context.Context, int) T, collect func(int, T)) {
	if tasks == 0 {
		return
	}
	type result struct {
		index int
		value T
	}
	parallel := faultConcurrency(jobs, workers, tasks)
	results := make(chan result, parallel)
	var pool sync.WaitGroup
	var next atomic.Int64
	for range parallel {
		pool.Go(func() {
			for ctx.Err() == nil || limitDetail(ctx, "") != "" {
				i := int(next.Add(1) - 1)
				if i >= tasks {
					return
				}
				results <- result{i, run(ctx, i)}
			}
		})
	}
	go func() { pool.Wait(); close(results) }()
	pending := make(map[int]T)
	printIndex := 0
	for finished := range results {
		pending[finished.index] = finished.value
		for value, ok := pending[printIndex]; ok; value, ok = pending[printIndex] {
			collect(printIndex, value)
			delete(pending, printIndex)
			printIndex++
		}
	}
}
