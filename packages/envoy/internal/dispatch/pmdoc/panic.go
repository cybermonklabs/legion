package pmdoc

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
)

// ErrPanic is a panic in this package's reader or renderer, recovered at the entry point that
// caught it: a bug here, never a shape of the caller's markdown, so callers answer it as an internal
// error. Its text begins with "panic: ".
var ErrPanic = errors.New("panic")

// panicked turns recovered, what recover returned in a function deferred around an entry point
// that reads or writes markdown, into the ErrPanic that entry point answers, so the bug fails that
// one call rather than the process: it sets result to its zero value and logs the panic with its
// stack. The entry point assigns the error to its own result in that deferred function.
func panicked[T any](result *T, reading string, recovered any) error {
	var zero T
	*result = zero
	slog.Error("pmdoc: "+reading+" panicked", "panic", recovered, "stack", string(debug.Stack()))
	return fmt.Errorf("%w: %s: %v", ErrPanic, reading, recovered)
}
