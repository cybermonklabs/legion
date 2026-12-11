package duty

import (
	"context"
	"sync"
)

// Work counts the background work an owner runs and waits for none to be left, and, once the
// owner stops it, refuses work that would begin after. Its zero value is ready.
//
// It is not a sync.WaitGroup: work may begin while Wait waits, from any count, zero included, and
// Wait waits for that work too. A WaitGroup forbids an Add that races a Wait from zero, and the
// owners that count here start work at shutdown (a request still in flight when the server stops
// waiting for its HTTP drain starts its keyed run then). A Wait therefore reads the count again
// each time idle closes, and returns only once it reads none running.
//
// An owner that must refuse work once its shutdown begins calls Stop, after which Begin and Go
// refuse and count nothing. Close is Stop then Wait, for an owner whose stop no other mutex
// guards. An owner whose workers need its own mutex while the wait runs calls Stop under that
// mutex, releases it, and then calls Wait: Close under the mutex would wait for workers that
// cannot end until it is released.
type Work struct {
	mu sync.Mutex
	// stopped is set by Stop: every later Begin is refused.
	stopped bool
	// running is how many units of work have begun and not yet ended.
	running int
	// idle is the channel a waiter blocks on while work runs: made by the first waiter of a run of
	// work (busy), so work no one waits for makes none, and closed and dropped when running falls
	// to zero.
	idle chan struct{}
}

// Begin counts n units of work as running, all or none, and answers true; once Stop has run it
// answers false and counts nothing, so the caller starts none of them. Each unit it counts ends
// with one Done. It may run while Wait waits, from zero included, and that Wait waits for these
// units too. It panics on an n below zero.
func (w *Work) Begin(n int) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.beginLocked(n)
}

// beginLocked is Begin's step; the caller holds w.mu.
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

// Done ends one unit of work that Begin counted; the count falling to zero lets every Wait
// return. It panics when no unit is running, since a Done that Begin did not count is a
// programming error.
func (w *Work) Done() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.doneLocked()
}

// doneLocked is Done's step; the caller holds w.mu.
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

// Go runs f on a goroutine of its own, counted from before it starts until it returns, and
// answers true; once Stop has run it answers false and runs nothing.
func (w *Work) Go(f func()) bool {
	if !w.Begin(1) {
		return false
	}
	go func() {
		defer w.Done()
		f()
	}()
	return true
}

// Wait returns once no work runs. Work may begin while it waits, from any count, zero included,
// and it waits for that work too. It does not stop admission: work may begin after it returns,
// unless the owner called Stop.
func (w *Work) Wait() {
	for idle := w.busy(); idle != nil; idle = w.busy() {
		<-idle
	}
}

// WaitContext is Wait that answers ctx.Err() once ctx ends first, and nil once no work runs. It
// reads the count before it reads ctx, so with no work running it answers nil at once even on a
// context that has already ended, and a caller may read whether work runs by calling it with an
// ended context. It starts no goroutine, so none is left behind when ctx ends.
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

// busy is the channel that closes once no work runs, or nil when none runs now. It makes the
// channel when the run of work has none yet.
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

// Stop refuses every later Begin and Go; work already running goes on, and its Done counts as
// before. It does not wait: an owner calls Wait after it, or Close for both.
func (w *Work) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
}

// Stopped reports whether Stop has run. An owner that refuses to queue an item without starting
// work for it reads this, and counts nothing.
func (w *Work) Stopped() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.stopped
}

// Close is Stop, then Wait: it refuses later work and returns once the work already running has
// ended. It is for an owner whose stop no other mutex guards. An owner whose workers need its own
// mutex while the wait runs calls Stop under that mutex, releases it, and then calls Wait.
func (w *Work) Close() {
	w.Stop()
	w.Wait()
}
