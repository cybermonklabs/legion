package pmdoc

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
)

var ErrPanic = errors.New("panic")

func panicked[T any](result *T, reading string, recovered any) error {
	var zero T
	*result = zero
	slog.Error("pmdoc: "+reading+" panicked", "panic", recovered, "stack", string(debug.Stack()))
	return fmt.Errorf("%w: %s: %v", ErrPanic, reading, recovered)
}
