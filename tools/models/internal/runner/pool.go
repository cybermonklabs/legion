package runner

import (
	"context"
	"slices"
	"sync"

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
	queue := make(chan int, tasks)
	for i := range tasks {
		if order != nil {
			i = order[i]
		}
		queue <- i
	}
	close(queue)
	runCheckPoolFrom(ctx, jobs, workers, tasks, queue, run, unfinished, collect)
}

// runCheckPoolWhenReady is runCheckPool that starts task i once ready[i] is closed: each time one
// more task is ready, it starts the ready ones in the order order gives, every index once, or in
// declaration order where order is nil. It still collects in declaration order. After an
// interrupt it starts no task, so one that was not ready never starts.
func runCheckPoolWhenReady[T any](ctx context.Context, jobs, workers int, ready []<-chan struct{}, order []int, run func(context.Context, int) T, unfinished func(T) bool, collect func(int, T, report.Usage)) {
	tasks := len(ready)
	queue := make(chan int, tasks)
	changed := make(chan struct{}, 1)
	for _, r := range ready {
		go func() {
			<-r
			select { // A signal already waiting covers this one: the next scan sees r closed.
			case changed <- struct{}{}:
			default:
			}
		}()
	}
	go func() {
		defer close(queue)
		pending := slices.Clone(order)
		if pending == nil {
			pending = make([]int, tasks)
			for i := range pending {
				pending[i] = i
			}
		}
		for len(pending) != 0 && interruptErr(ctx) == nil {
			waiting := make([]int, 0, len(pending))
			for _, i := range pending {
				select {
				case <-ready[i]:
					queue <- i
				default:
					waiting = append(waiting, i)
				}
			}
			if pending = waiting; len(pending) != 0 {
				<-changed
			}
		}
	}()
	runCheckPoolFrom(ctx, jobs, workers, tasks, queue, run, unfinished, collect)
}

// runCheckPoolFrom runs the tasks queue gives, in that order, each once one of the pool's turns is
// free, and collects in declaration order. The pool has a turn for each task the --jobs pool holds
// workers for at once. A task holds its turn until it ends or first waits for a result another
// worker is producing (idle), so the pool starts its next task meanwhile.
func runCheckPoolFrom[T any](ctx context.Context, jobs, workers, tasks int, queue <-chan int, run func(context.Context, int) T, unfinished func(T) bool, collect func(int, T, report.Usage)) {
	if tasks == 0 {
		return
	}
	type result struct {
		index int
		value T
		used  report.Usage
	}
	turns := newSlots(faultConcurrency(jobs, workers, tasks))
	results := make(chan result, tasks)
	go func() {
		var pool sync.WaitGroup
		for i := range queue {
			// Every task returns at the model's deadline, which still runs each task, so the
			// wait for a turn needs no context to end.
			turns.acquire(context.Background(), 1)
			if interruptErr(ctx) != nil {
				turns.release(1)
				continue
			}
			pool.Go(func() {
				turn := sync.OnceFunc(func() { turns.release(1) })
				defer turn()
				value, used := measure(ctx, func(ctx context.Context) T { return run(context.WithValue(ctx, turnKey{}, turn), i) })
				results <- result{i, value, used}
			})
		}
		pool.Wait()
		close(results)
	}()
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

// turnKey keys, in a pool task's context, what gives the task's turn back to its pool.
type turnKey struct{}

// idle waits until done is closed. A pool's task gives its turn back for good, so the pool starts
// another task meanwhile, and the task then goes on without one: what it starts after the wait,
// such as the TLC run of a check whose transpile has ended, asks for its slots at once, and the
// slots alone bound it. What closes done needs no turn: the check that runs a transpile keeps its
// own, and a fault's start runs outside the pool. So at one turn, as with --jobs 1, no task of a
// stage starts while another's transpile runs, and the stage keeps its order.
func idle(ctx context.Context, done <-chan struct{}) {
	select {
	case <-done:
		return
	default:
	}
	if turn, _ := ctx.Value(turnKey{}).(func()); turn != nil {
		turn()
	}
	<-done
}
