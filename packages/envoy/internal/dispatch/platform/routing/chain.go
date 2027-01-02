package routing

import (
	"context"
	"errors"
	"reflect"

	"github.com/danielgtaylor/huma/v2"
)

// Chain is what the policy layer knows of a request beside its parameters and its body. An input
// embeds it.
type Chain struct{ request *Request }

func (chain *Chain) Callers() Callers { return chain.request.Callers }

// BindDecoded binds an operation at an address whose answers may not change: the chain's decoder has
// read the request, and the handler gets what it accepted in the input's fields.
func BindDecoded[I, O any](op Operation[I, O], h func(context.Context, *I) (*O, error), hooks Hooks) Binding {
	facts := op.Facts()
	return Binding{facts: facts, hooks: hooks, typed: true, handled: h != nil, register: func(api huma.API, registered huma.Operation) {
		huma.Register(api, registered, func(ctx context.Context, _ *struct{}) (*O, error) {
			request, ok := RequestOf(ctx)
			if !ok {
				return nil, errors.New("the request reached its handler with no request value")
			}
			input := new(I)
			fill(reflect.ValueOf(input).Elem(), request)
			output, err := h(ctx, input)
			if refusal, refused := errors.AsType[*Problem](err); refused && refusal.code != "" && request.Refused != nil {
				request.Refused(refusal)
			}
			return output, err
		})
	}}
}

func fill(input reflect.Value, request *Request) {
	for index := range input.NumField() {
		field, into := input.Type().Field(index), input.Field(index)
		name, inPath := field.Tag.Lookup("path")
		switch {
		case field.Type == reflect.TypeFor[Chain]():
			into.Set(reflect.ValueOf(Chain{request: request}))
		case field.Type == reflect.TypeOf(request.Query):
			into.Set(reflect.ValueOf(request.Query))
		case inPath:
			into.SetString(request.PathValue(name))
		case field.Name != "Body" || request.Body == nil:
		case field.Type.Kind() == reflect.Pointer:
			into.Set(reflect.New(field.Type.Elem()))
			into.Elem().Set(reflect.ValueOf(request.Body))
		default:
			into.Set(reflect.ValueOf(request.Body))
		}
	}
}
