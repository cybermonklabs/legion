package pmdoc

import (
	"sync/atomic"
	"time"
)

var (
	blockWork atomic.Pointer[func(bytes int)]
	readBacks atomic.Pointer[func(bytes int)]
	steps     atomic.Pointer[func(Step)]
)

func countWork(counter *atomic.Pointer[func(bytes int)], bytes int) {
	if report := counter.Load(); report != nil {
		(*report)(bytes)
	}
}

// CountBlockWorkForTest calls report with the bytes of Markdown of each block that this process
// renders or parses by itself, until stop is called: once for the render of a block that is read
// back alone, once more for the parse of it, and once for each block that a splice renders from its
// node. The lines that a splice copies from the rendering before it, and every pass over a whole
// document, are outside the count. It counts for the whole process, from any goroutine, so report
// must be safe for concurrent use, and a test that calls it runs beside no other.
func CountBlockWorkForTest(report func(bytes int)) (stop func()) {
	previous := blockWork.Swap(&report)
	return func() { blockWork.Store(previous) }
}

// CountReadBacksForTest calls report with the bytes of Markdown of each whole document that this
// process parses to compare it with the document it was written from, until stop is called. It
// counts for the whole process, as CountBlockWorkForTest does.
func CountReadBacksForTest(report func(bytes int)) (stop func()) {
	previous := readBacks.Swap(&report)
	return func() { readBacks.Store(previous) }
}

// Step is one timed step of an edit. Bytes is the length of the Markdown it covers, or 0 where the
// step is not one pass over Markdown.
type Step struct {
	Name, Outcome string
	Bytes         int
	Began         time.Time
	Took          time.Duration
}

// ClockStepsForTest calls report with each Step of this process until stop is called. One step can
// run inside another, and both are reported.
func ClockStepsForTest(report func(Step)) (stop func()) {
	previous := steps.Swap(&report)
	return func() { steps.Store(previous) }
}

// ClockStep starts the clock of a step, and done stops it.
func ClockStep(name string) (done func(bytes int, outcome string)) {
	report := steps.Load()
	if report == nil {
		return func(int, string) {}
	}
	began := time.Now()
	return func(bytes int, outcome string) {
		(*report)(Step{Name: name, Outcome: outcome, Bytes: bytes, Began: began, Took: time.Since(began)})
	}
}
