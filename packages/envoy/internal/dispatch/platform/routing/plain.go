package routing

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"reflect"

	"github.com/danielgtaylor/huma/v2"
)

// Chain is what the policy layer knows of a request beside its parameters and its body. An input
// embeds it, and Huma fills it in its resolver step.
type Chain struct{ request *Request }

func (chain *Chain) Resolve(ctx huma.Context) []error {
	request, ok := RequestOf(ctx.Context())
	if !ok {
		return []error{errors.New("the request reached Huma with no request value")}
	}
	chain.request = request
	return nil
}

func (chain *Chain) Callers() Callers { return chain.request.Callers }

// DeclarePlain is Declare for an input and an output in Huma's own form: each fact that the policy
// layer needs of the types is read from them.
func DeclarePlain[I, O any](set *Set, op Operation[I, O]) Operation[I, O] {
	if body, ok := reflect.TypeFor[I]().FieldByName("Body"); ok {
		op.Body = RequestBody{Kind: BodyJSON, Type: reflect.Zero(body.Type).Interface()}
	}
	op.Answers.Status = cmp.Or(op.Huma.DefaultStatus, http.StatusOK)
	if body, ok := reflect.TypeFor[O]().FieldByName("Body"); ok {
		op.Answers.Response = reflect.Zero(body.Type).Interface()
	}
	return Declare(set, op)
}

// BindPlain binds the operation to a handler that gets what Huma read.
func BindPlain[I, O any](op Operation[I, O], h func(context.Context, *I) (*O, error), hooks Hooks) Binding {
	facts := op.Facts()
	return Binding{facts: facts, hooks: hooks, typed: true, handled: h != nil, register: func(api huma.API, registered huma.Operation) {
		registered.RejectUnknownQueryParameters = true
		huma.Register(api, registered, h)
	}}
}

// Optional is a parameter that the request can leave out, which Huma takes in place of a pointer.
type Optional[T any] struct {
	Value T
	Set   bool
}

func (o *Optional[T]) Receiver() reflect.Value      { return reflect.ValueOf(&o.Value).Elem() }
func (o *Optional[T]) OnParamSet(isSet bool, _ any) { o.Set = isSet }
func (o Optional[T]) Schema(r huma.Registry) *huma.Schema {
	return huma.SchemaFromType(r, reflect.TypeFor[T]())
}

// BindDecoded binds the same declaration at an address whose answers may not change: the chain's
// decoder has read the request, and fill copies what it accepted into the input's tagged fields.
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
			return h(ctx, input)
		})
	}}
}

func fill(input reflect.Value, request *Request) {
	query := map[string]reflect.Value{}
	if request.Query != nil {
		read := reflect.ValueOf(request.Query)
		for _, field := range reflect.VisibleFields(read.Type()) {
			if key, tagged := field.Tag.Lookup("query"); tagged {
				query[key] = read.FieldByIndex(field.Index)
			}
		}
	}
	for index := range input.NumField() {
		field, into := input.Type().Field(index), input.Field(index)
		if field.Type == reflect.TypeFor[Chain]() {
			into.Set(reflect.ValueOf(Chain{request: request}))
		} else if name, tagged := field.Tag.Lookup("path"); tagged {
			into.SetString(request.PathValue(name))
		} else if key, tagged := field.Tag.Lookup("query"); tagged {
			if read, held := query[key]; held {
				into.Set(read)
			}
		} else if field.Name == "Body" && request.Body != nil {
			into.Set(reflect.ValueOf(request.Body))
		}
	}
}

// QueryOf is the query type that the decoder compiles for an input: its query fields alone.
func QueryOf[I any]() reflect.Type {
	var fields []reflect.StructField
	for _, field := range reflect.VisibleFields(reflect.TypeFor[I]()) {
		if _, tagged := field.Tag.Lookup("query"); tagged && field.IsExported() {
			field.Index, field.Offset = nil, 0
			fields = append(fields, field)
		}
	}
	return reflect.StructOf(fields)
}
