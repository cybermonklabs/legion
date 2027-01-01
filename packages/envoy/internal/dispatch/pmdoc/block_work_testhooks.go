//go:build testhooks

package pmdoc

import "sync/atomic"

var (
	blockWork    atomic.Pointer[func(bytes int)]
	readBacks    atomic.Pointer[func(bytes int)]
	writeRenders atomic.Pointer[func(markdown string)]
)

func countBlockWork(bytes int) { countWork(&blockWork, bytes) }

type renderCounts struct {
	copied int
}

func (c *renderCounts) countCopied(bytes int) { c.copied += bytes }

func (c *renderCounts) countRendered(bytes int) {
	countBlockWork(bytes - c.copied)
	c.copied = 0
}

func countReadBack(bytes int) { countWork(&readBacks, bytes) }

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
// process parses to compare it with the document it was written from, or to measure it, until stop
// is called. It counts for the whole process, as CountBlockWorkForTest does.
func CountReadBacksForTest(report func(bytes int)) (stop func()) {
	previous := readBacks.Swap(&report)
	return func() { readBacks.Store(previous) }
}

func countWriteRender(markdown string) {
	if report := writeRenders.Load(); report != nil {
		(*report)(markdown)
	}
}

// CountWriteRendersForTest reports the renders made to check an upload's
// Markdown. The recorder must be safe for concurrent use.
func CountWriteRendersForTest(report func(markdown string)) (stop func()) {
	previous := writeRenders.Swap(&report)
	return func() { writeRenders.Store(previous) }
}
