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

func (w *Work) launch(work func()) {
	go func() {
		defer w.Done()
		work()
	}()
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
