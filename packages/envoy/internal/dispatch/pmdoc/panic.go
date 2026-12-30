package pmdoc

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync/atomic"
)

var ErrPanic = errors.New("panic")

var panicLines atomic.Pointer[slog.Logger]

// LogPanicsTo sends the line of each panic that ends in ErrPanic to logger in place of the default
// logger, until restore is called. That line alone holds the panic's value and stack, and the code
// that writes it cannot tell a request from a background job, so a server passes a logger whose
// output keeps no caller waiting.
func LogPanicsTo(logger *slog.Logger) (restore func()) {
	previous := panicLines.Swap(logger)
	return func() { panicLines.Store(previous) }
}

func recoverPanic[T any](result *T, err *error, reading string) {
	if recovered := recover(); recovered != nil {
		var zero T
		*result = zero
		*err = fmt.Errorf("%w: %s: %v", ErrPanic, reading, recovered)
		cmp.Or(panicLines.Load(), slog.Default()).Error("pmdoc: "+reading+" panicked", "panic", recovered, "stack", string(debug.Stack()))
	}
}
