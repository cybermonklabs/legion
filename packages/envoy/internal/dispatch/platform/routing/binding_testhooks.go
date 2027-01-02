//go:build testhooks

package routing

import (
	"context"
	"errors"
	"net/http"
)

// BindInputForTest binds an operation whose request the decoder does not read to a handler that gets the
// input as Huma read and checked it.
func BindInputForTest[I, O any](op Operation[I, O], h func(context.Context, *I) (*O, error), hooks Hooks) Binding {
	return bindTyped(op, h, hooks).WithInputReader(func(*http.Request) (any, error) {
		return nil, errors.New("Huma reads the request of this operation")
	})
}
