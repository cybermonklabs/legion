package testwait

import (
	"context"
	"sync"
)

// WaitedOn is ctx with reached run once, at the first read of its Done: a select reads Done as it
// begins, so reached tells that the code under test has come to its wait. Code that first derives a
// context from ctx, as with context.WithCancel or context.WithTimeout, reads Done there, before it
// waits, and so does code that first asks whether ctx has ended.
func WaitedOn(ctx context.Context, reached func()) context.Context {
	return waitedOn{Context: ctx, reached: sync.OnceFunc(reached)}
}

type waitedOn struct {
	context.Context
	reached func()
}

func (w waitedOn) Done() <-chan struct{} {
	w.reached()
	return w.Context.Done()
}
