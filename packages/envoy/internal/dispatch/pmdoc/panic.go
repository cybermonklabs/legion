package pmdoc

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
)

var ErrPanic = errors.New("panic")

func recoverPanic[T any](result *T, err *error, reading string) {
	if recovered := recover(); recovered != nil {
		var zero T
		*result = zero
		if recovered == pastByteLimit {
			*err = pastByteLimit
			return
		}
		*err = fmt.Errorf("%w: %s: %v", ErrPanic, reading, recovered)
		slog.Error("pmdoc: "+reading+" panicked", "panic", recovered, "stack", string(debug.Stack()))
	}
}
