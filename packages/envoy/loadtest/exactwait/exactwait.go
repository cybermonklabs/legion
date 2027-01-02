// Package exactwait wakes the relays of the load tests at the moment that they promised. A sleep of
// less than a millisecond can take more than one, which would double the round trip that a load test
// says it adds. One goroutine stays awake for the end of every wait, so many connections that wait at
// once cost one processor and not one each.
package exactwait

import (
	"container/heap"
	"context"
	"runtime"
	"time"
)

const awake = 2 * time.Millisecond

type waiter struct {
	due  time.Time
	done chan struct{}
}

type waiters []waiter

func (w waiters) Len() int           { return len(w) }
func (w waiters) Less(i, j int) bool { return w[i].due.Before(w[j].due) }
func (w waiters) Swap(i, j int)      { w[i], w[j] = w[j], w[i] }
func (w *waiters) Push(x any)        { *w = append(*w, x.(waiter)) }
func (w *waiters) Pop() any {
	last := (*w)[len(*w)-1]
	*w = (*w)[:len(*w)-1]
	return last
}

// Clock ends waits at their time until its context ends.
type Clock struct {
	ctx   context.Context
	added chan waiter
}

func NewClock(ctx context.Context) *Clock {
	c := &Clock{ctx: ctx, added: make(chan waiter, 1024)}
	go c.run()
	return c
}

// Until returns at due, or as soon as the clock's context has ended.
func (c *Clock) Until(due time.Time) {
	if !time.Now().Before(due) {
		return
	}
	done := make(chan struct{})
	select {
	case c.added <- waiter{due, done}:
	case <-c.ctx.Done():
		return
	}
	select {
	case <-done:
	case <-c.ctx.Done():
	}
}

func (c *Clock) run() {
	var waiting waiters
	for c.ctx.Err() == nil {
		var asleep <-chan time.Time
		if len(waiting) > 0 {
			left := time.Until(waiting[0].due)
			if left <= 0 {
				close(heap.Pop(&waiting).(waiter).done)
				continue
			}
			if left <= awake {
				select {
				case next := <-c.added:
					heap.Push(&waiting, next)
				default:
					runtime.Gosched()
				}
				continue
			}
			asleep = time.After(left - awake)
		}
		select {
		case next := <-c.added:
			heap.Push(&waiting, next)
		case <-asleep:
		case <-c.ctx.Done():
		}
	}
}
