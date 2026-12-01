package runner

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// unfinishedRows reports a task that an interrupt cut short: it returned no row, or a row
// without a result.
func unfinishedRows(rows []report.Row) bool {
	return len(rows) == 0 || slices.ContainsFunc(rows, func(row report.Row) bool { return row.Verdict.Status == verdict.NoResult })
}

// runCheckPool collects results in declaration order, not completion order.
// A model deadline still runs and collects every task, which records its rows. An interrupt
// starts nothing after it, and collection stops at the first result it left unfinished, so the
// stage records only the checks that finished before it, in order.
func runCheckPool[T any](ctx context.Context, jobs, workers, tasks int, run func(context.Context, int) T, unfinished func(T) bool, collect func(int, T)) {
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
			for interruptErr(ctx) == nil {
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
	printIndex, stopped := 0, false
	for finished := range results {
		if stopped {
			continue // Drain the workers without recording unfinished checks.
		}
		pending[finished.index] = finished.value
		for value, ok := pending[printIndex]; ok; value, ok = pending[printIndex] {
			if interruptErr(ctx) != nil && unfinished(value) {
				stopped = true
				break
			}
			collect(printIndex, value)
			delete(pending, printIndex)
			printIndex++
		}
	}
}
