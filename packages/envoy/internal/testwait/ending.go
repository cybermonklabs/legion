package testwait

import (
	"context"
	"sync"
)

// Ending is a context with ctx's values that ends when the test calls end, with the error it gives:
// context.DeadlineExceeded for a call that ran out of time, and context.Canceled for a caller that left.
// So a test of either waits for no clock. It does not end with ctx.
func Ending(ctx context.Context) (ending context.Context, end func(error)) {
	e := &endingContext{Context: ctx, done: make(chan struct{})}
	return e, func(err error) {
		e.once.Do(func() {
			e.err = err
			close(e.done)
		})
	}
}

type endingContext struct {
	context.Context
	once sync.Once
	done chan struct{}
	err  error // written before done closes
}

func (e *endingContext) Done() <-chan struct{} { return e.done }

func (e *endingContext) Err() error {
	select {
	case <-e.done:
		return e.err
	default:
		return nil
	}
}
