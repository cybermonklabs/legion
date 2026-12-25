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

// namedStep is what initNamed sets as the package initializes: a literal that runs the function
// the initializer names, Step.
var namedStep func()

var _ = initNamed(Step)

func initNamed(step func()) bool {
	namedStep = func() { step() }
	return true
}

// RunNamed runs namedStep and openStep where each is set, namedHook, which holds a function by its
// name, and stepHook through three values no function, variable or field names at the call.
func RunNamed() {
	if namedStep != nil {
		namedStep()
	}
	if openStep != nil {
		openStep()
	}
	namedHook()
	tieredSteps[0]["closed"]()
	anyStep.(func())()
	(*hookPointer())()
}

var namedHook = stepHook

func stepHook() { _ = Bounded(context.Background()) }

// tieredSteps, anyStep and hookPointer hold stepHook as an element of an element, as the value a
// type assertion answers and behind the pointer a call answers. The summary keeps each call through
// them, so the census reads it and reports what it cannot follow.
var tieredSteps = []map[string]func(){{"closed": stepHook}}

var anyStep any = stepHook

var pointedHook = stepHook

func hookPointer() *func() { return &pointedHook }

// openSteps is a map fillOpen writes each value of a map it is handed into, a store the census
// cannot follow, so the element the initializer passes initOpen is unread.
var openSteps = map[string]func(){}

func fillOpen(from map[string]func()) {
	for key, step := range from {
		openSteps[key] = step
	}
}

var _ = initOpen(openSteps["closed"])

var openStep func()

func initOpen(step func()) bool {
	openStep = func() { step() }
	return true
}
