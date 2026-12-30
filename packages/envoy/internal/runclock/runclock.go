// Package runclock stands in for the package time, and for testing/synctest, in the files of the shared runs. The run
// itself moves the clock, in one goroutine, so that no event costs a goroutine or a timer. A process plays one run at a
// time with it.
package runclock

import (
	"container/heap"
	"testing"
	"time"
)

type (
	Duration = time.Duration
	Time     = time.Time
)

const (
	Nanosecond  = time.Nanosecond
	Microsecond = time.Microsecond
	Millisecond = time.Millisecond
	Second      = time.Second
	Minute      = time.Minute
	Hour        = time.Hour
)

type event struct {
	at     Time
	number uint64
	do     func()
}

type events []event

func (e events) Len() int { return len(e) }
func (e events) Less(i, j int) bool {
	return e[i].at.Before(e[j].at) || e[i].at.Equal(e[j].at) && e[i].number < e[j].number
}
func (e events) Swap(i, j int) { e[i], e[j] = e[j], e[i] }
func (e *events) Push(x any)   { *e = append(*e, x.(event)) }
func (e *events) Pop() any {
	last := (*e)[len(*e)-1]
	(*e)[len(*e)-1] = event{}
	*e = (*e)[:len(*e)-1]
	return last
}

var (
	now   Time
	queue events
	count uint64
)

func Now() Time             { return now }
func Since(t Time) Duration { return now.Sub(t) }
func Until(t Time) Duration { return t.Sub(now) }
func AfterFunc(d Duration, do func()) {
	count++
	heap.Push(&queue, event{now.Add(max(d, 0)), count, do})
}

// Sleep plays all that falls into the next d.
func Sleep(d Duration) {
	end := now.Add(max(d, 0))
	for len(queue) > 0 && !queue[0].at.After(end) {
		e := heap.Pop(&queue).(event)
		now = e.at
		e.do()
	}
	now = end
}

// Test begins a run at the time at which a bubble of testing/synctest begins.
func Test(t *testing.T, play func(*testing.T)) {
	now, queue, count = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), nil, 0
	play(t)
}
