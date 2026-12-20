// Package clock bounds a request's context; package api does not import it.
package clock

import "context"

// deadline implements context.Context, its other methods promoted from the embedded Context, so
// its Err is the error the server gave it.
type deadline struct {
	context.Context
	err error
}

func (d deadline) Err() error { return d.err }

// Within answers ctx with err as its Err.
func Within(ctx context.Context, err error) context.Context { return deadline{Context: ctx, err: err} }
