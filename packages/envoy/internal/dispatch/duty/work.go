package duty

import (
	"context"
	"sync"
)

type Work struct {
	mu      sync.Mutex
	stopped bool
	running int
	idle    chan struct{}
}

func (w *Work) Begin(n int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.beginLocked(n)
}

func (w *Work) beginLocked(n int) bool {
	if n < 0 {
		panic("duty: Work.Begin of a negative count")
	}
	if w.stopped {
		return false
	}
	w.running += n
	return true
}

func (w *Work) Done() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.doneLocked()
}

func (w *Work) doneLocked() {
	if w.running == 0 {
		panic("duty: Work.Done with no work running")
	}
	w.running--
	if w.running == 0 && w.idle != nil {
		close(w.idle)
		w.idle = nil
	}
}

func (w *Work) Go(first func(), rest ...func()) bool {
	if !w.Begin(1 + len(rest)) {
		return false
	}
	w.launch(first)
	for _, work := range rest {
		w.launch(work)
	}
	return true
}

// GoHeld starts work for a caller that runs on a place w already counts, and counts it on a place
// of its own. Stop does not refuse it, since the work it belongs to was admitted before. It panics
// where w counts nothing.
func (w *Work) GoHeld(work func()) {
	w.mu.Lock()
	if w.running == 0 {
		w.mu.Unlock()
		panic("duty: Work.GoHeld with no work running")
	}
	w.running++
	w.mu.Unlock()
	w.launch(work)
}

func (w *Work) launch(work func()) {
	go func() {
		defer w.Done()
		work()
	}()
}

// Reserve holds one place on w's count for work the caller starts later with the reservation's
// Go, or gives back with its Release. It answers false, holding nothing, once w is stopped. A Go
// on a held place is never refused, so a caller that reserves before it commits never commits
// work that a later Stop drops.
func (w *Work) Reserve() (*Reservation, bool) {
	if !w.Begin(1) {
		return nil, false
	}
	return &Reservation{work: w}, true
}

// Reservation is one place on a Work's count that Reserve holds. One goroutine uses it.
type Reservation struct {
	work *Work
	used bool
}

// Go starts work on the reserved place, which the work's return gives back.
func (r *Reservation) Go(work func()) {
	if r.used {
		panic("duty: a Reservation started or released twice")
	}
	r.used = true
	r.work.launch(work)
}

// Release gives the reserved place back unused. After Go it does nothing, so a caller can defer
// it beside the Go of its success path.
func (r *Reservation) Release() {
	if r.used {
		return
	}
	r.used = true
	r.work.Done()
}

func (w *Work) Wait() {
	for idle := w.busy(); idle != nil; idle = w.busy() {
		<-idle
	}
}

func (w *Work) WaitContext(ctx context.Context) error {
	for idle := w.busy(); idle != nil; idle = w.busy() {
		if err := ctx.Err(); err != nil {
			return err
		}
		select {
		case <-idle:
		case <-ctx.Done():
		}
	}
	return nil
}

func (w *Work) busy() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running == 0 {
		return nil
	}
	if w.idle == nil {
		w.idle = make(chan struct{})
	}
	return w.idle
}

// Idle returns a channel that closes once w counts nothing, and is closed already where it counts
// nothing now. It never reopens for work that begins later.
func (w *Work) Idle() <-chan struct{} {
	if idle := w.busy(); idle != nil {
		return idle
	}
	idle := make(chan struct{})
	close(idle)
	return idle
}

func (w *Work) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
}

func (w *Work) Stopped() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stopped
}

func (w *Work) Running() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}

func (w *Work) Close() {
	w.Stop()
	w.Wait()
}
