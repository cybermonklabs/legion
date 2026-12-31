package testwait

import (
	"context"
	"sync"
)

// WaitedOn is ctx with reached run once, at the first read of its Done: a select reads Done as it
// begins, so reached tells that the code under test has come to its wait.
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
