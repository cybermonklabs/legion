//go:build testhooks

package routing

import (
	"context"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

// BindHandler binds a generated operation to a handler that takes the request and the writer the
// chain gives it, and reads its input with Operation.Input; Huma's own read and write steps never run.
func BindHandler[I, O any](op Operation[I, O], h http.HandlerFunc, hooks Hooks) Binding {
	facts, shape := op.Facts(), op.input()
	return Binding{facts: facts, shape: shape, hooks: hooks, handled: h != nil, handler: h, register: func(api huma.API, facts OperationFacts) {
		register[I, O](api, facts, shape, nil, func(context.Context) (*O, error) {
			return nil, fmt.Errorf("%s %s: Huma reached the handler step of a generated operation", facts.Ref.Method, facts.Ref.Path)
		})
	}}
}
