package testwait

import (
	"context"
	"sync/atomic"
)

// WaitedOn is ctx with reached run once, at the first read of its Done: a select reads Done as it
// begins, so reached tells that the code under test has come to its wait. Code that first derives a
// context from ctx, as with context.WithCancel or context.WithTimeout, reads Done there, before it
// waits, and so does code that first asks whether ctx has ended: see WaitedOnRead.
func WaitedOn(ctx context.Context, reached func()) context.Context {
	return WaitedOnRead(ctx, 1, reached)
}

// WaitedOnRead is WaitedOn for code that waits at its read-th read of Done, counted from one.
func WaitedOnRead(ctx context.Context, read int32, reached func()) context.Context {
	return &waitedOn{Context: ctx, read: read, reached: reached}
}

type waitedOn struct {
	context.Context
	read    int32
	reads   atomic.Int32
	reached func()
}

func (w *waitedOn) Done() <-chan struct{} {
	if w.reads.Add(1) == w.read {
		w.reached()
	}
	return w.Context.Done()
}
