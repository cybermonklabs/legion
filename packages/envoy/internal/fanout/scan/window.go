package scan

import "sync"

// WindowMax is a count and the largest it reached in the current timed window, which Take ends.
// One mutex guards both, so a Take on another goroutine than Set's misses no count: each falls in
// the window of the first Take after its Set, and a window in which no count is set reads the one
// held through it.
type WindowMax struct {
	mu             sync.Mutex
	count, largest int
}

// Set takes n as the count.
func (w *WindowMax) Set(n int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.count, w.largest = n, max(w.largest, n)
}

// Take ends the current window and answers the largest the count reached in it, at least the count
// it began with, and begins the next window at the count now.
func (w *WindowMax) Take() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	largest := w.largest
	w.largest = w.count
	return largest
}
