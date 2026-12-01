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

// runCheckPool collects results in declaration order, not completion order, each with what it
// used: the span it ran in, from the moment the pool started it to its return, and its meter.
// A model deadline still runs and collects every task, which records its rows. An interrupt
// starts nothing after it, and collection stops at the first result it left unfinished, so the
// stage records only the checks that finished before it, in order.
func runCheckPool[T any](ctx context.Context, jobs, workers, tasks int, run func(context.Context, int) T, unfinished func(T) bool, collect func(int, T, report.Usage)) {
	runCheckPoolInOrder(ctx, jobs, workers, tasks, nil, run, unfinished, collect)
}

// runCheckPoolInOrder is runCheckPool that starts the tasks in the order order gives, every
// index once, or in declaration order where order is nil; it still collects in declaration order.
func runCheckPoolInOrder[T any](ctx context.Context, jobs, workers, tasks int, order []int, run func(context.Context, int) T, unfinished func(T) bool, collect func(int, T, report.Usage)) {
	if tasks == 0 {
		return
	}
	type result struct {
		index int
		value T
		used  report.Usage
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
				if order != nil {
					i = order[i]
				}
				value, used := measure(ctx, func(ctx context.Context) T { return run(ctx, i) })
				results <- result{i, value, used}
			}
		})
	}
	go func() { pool.Wait(); close(results) }()
	pending := make(map[int]result)
	printIndex, stopped := 0, false
	for finished := range results {
		if stopped {
			continue // Drain the workers without recording unfinished checks.
		}
		pending[finished.index] = finished
		for done, ok := pending[printIndex]; ok; done, ok = pending[printIndex] {
			if interruptErr(ctx) != nil && unfinished(done.value) {
				stopped = true
				break
			}
			collect(printIndex, done.value, done.used)
			delete(pending, printIndex)
			printIndex++
		}
	}
}
