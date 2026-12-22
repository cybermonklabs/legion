package plantinert

import (
	"context"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/plantlimit"
)

// Spent runs, in a literal it hands sync.Once, what plantlimit.Take answers: a call of another
// package whose callee holds no call or effect but returns a literal, as a rate limiter's take does.
func Spent() {
	var once sync.Once
	once.Do(func() {
		giveBack := func() {}
		if back, ok := plantlimit.Take(); ok {
			giveBack = back
		}
		giveBack()
	})
}

// Stopped defers a call of stop, which a later statement gives a call's result: the deferred
// literal runs after it, so it can run either value.
func Stopped(ctx context.Context) {
	stop := func() {}
	defer func() { stop() }()
	_, stop = context.WithCancel(ctx)
}

// Valve's Open sets valveStep to a literal that runs Open's parameter. No call names Open, but
// openValve takes it as a value, which a call through the value can run with any argument.
type Valve struct{}

var valveStep func() error

func (*Valve) Open(converted func(error)) {
	valveStep = func() error {
		converted(nil)
		return nil
	}
}

var openValve = (*Valve).Open

// RunValve runs valveStep where one is set.
func RunValve() error {
	if valveStep == nil {
		return nil
	}
	return valveStep()
}
