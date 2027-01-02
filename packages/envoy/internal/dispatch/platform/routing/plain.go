package routing

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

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

// Callers resolves the request's caller.
func (chain *Chain) Callers() Callers { return chain.request.Callers }

// Owner is what the request works on, as the server decided it by the owner keys that the operation's
// policy states. It panics where the policy states none.
func (chain *Chain) Owner() DecidedOwner {
	if chain.request.Owner == nil {
		panic("the handler asks for the owner of its request, and the policy of its operation states no owner keys")
	}
	return *chain.request.Owner
}

// Header is a header of the request that the document states for no route of its own, such as
// Dispatch-Trees. One that it does state is a field of the input.
func (chain *Chain) Header(name string) string { return chain.request.Headers.Get(name) }

// DeclarePlain is Declare for an input and an output in Huma's own form: each fact that the policy
// layer and today's decoder need of the types is read from them. A Body that is a pointer can be left
// out of the request, as Huma has it.
func DeclarePlain[I, O any](set *Set, op Operation[I, O]) Operation[I, O] {
	if query := QueryOf[I](); op.Query == nil && query.NumField() > 0 {
		op.Query = reflect.Zero(query).Interface()
	}
	if body, ok := reflect.TypeFor[I]().FieldByName("Body"); ok {
		held, optional := body.Type, body.Type.Kind() == reflect.Pointer
		if optional {
			held = held.Elem()
		}
		op.Body = RequestBody{Kind: BodyJSON, Type: reflect.Zero(held).Interface(), Optional: optional}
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
		huma.Register(api, registered, func(ctx context.Context, input *I) (*O, error) {
			request, _ := RequestOf(ctx)
			output, err := h(ctx, input)
			return output, noted(request, err)
		})
	}}
}

// Optional is a parameter that the request can leave out, which Huma takes in place of a pointer.
type Optional[T any] struct {
	Value T
	Set   bool
}

// Receiver is where Huma puts the value.
func (o *Optional[T]) Receiver() reflect.Value { return reflect.ValueOf(&o.Value).Elem() }

// OnParamSet hears from Huma whether the request gave the parameter.
func (o *Optional[T]) OnParamSet(isSet bool, _ any) { o.Set = isSet }

// Schema is the schema of the value alone.
func (o Optional[T]) Schema(r huma.Registry) *huma.Schema {
	return huma.SchemaFromType(r, reflect.TypeFor[T]())
}

type optionalParam interface {
	huma.ParamWrapper
	huma.ParamReactor
}

// BindDecoded binds the same declaration at an address whose answers may not change: the chain's
// decoder has read the request, and fill copies what it accepted into the input's tagged fields.
func BindDecoded[I, O any](op Operation[I, O], h func(context.Context, *I) (*O, error), hooks Hooks) Binding {
	facts := op.Facts()
	return Binding{facts: facts, hooks: hooks, typed: true, handled: h != nil, register: func(api huma.API, registered huma.Operation) {
		huma.Register(api, registered, func(ctx context.Context, _ *struct{}) (*O, error) {
			request, ok := RequestOf(ctx)
			if !ok {
				return nil, fmt.Errorf("%s %s: the request reached its handler with no request value", facts.Ref.Method, facts.Ref.Path)
			}
			input := new(I)
			fill(reflect.ValueOf(input).Elem(), request)
			output, err := h(ctx, input)
			return output, noted(request, err)
		})
	}}
}

func noted(request *Request, err error) error {
	refusal, refused := errors.AsType[*Problem](err)
	if !refused {
		return err
	}
	if refusal.code == "" {
		return fmt.Errorf("the handler answered an error that Huma made, %d %q, which has no code of the API", refusal.status, refusal.message)
	}
	if request != nil && request.Refused != nil {
		request.Refused(refusal)
	}
	return err
}

func fill(input reflect.Value, request *Request) {
	query := map[string]reflect.Value{}
	if request.Query != nil {
		read := reflect.ValueOf(request.Query)
		for _, field := range reflect.VisibleFields(read.Type()) {
			if key, _, _ := strings.Cut(field.Tag.Get("query"), ","); key != "" {
				query[key] = read.FieldByIndex(field.Index)
			}
		}
	}
	for _, field := range reflect.VisibleFields(input.Type()) {
		if !field.IsExported() {
			continue
		}
		into := input.FieldByIndex(field.Index)
		if field.Type == reflect.TypeFor[Chain]() {
			into.Set(reflect.ValueOf(Chain{request: request}))
		} else if name := field.Tag.Get("path"); name != "" {
			into.SetString(request.PathValue(name))
		} else if name := field.Tag.Get("header"); name != "" {
			into.SetString(request.Headers.Get(name))
		} else if key, _, _ := strings.Cut(field.Tag.Get("query"), ","); key != "" {
			if read, held := query[key]; held {
				fillParam(into, read)
			}
		} else if field.Name == "Body" && len(field.Index) == 1 && request.Body != nil {
			body := reflect.ValueOf(request.Body)
			if into.Kind() == reflect.Pointer && body.Kind() != reflect.Pointer {
				into.Set(reflect.New(into.Type().Elem()))
				into = into.Elem()
			}
			into.Set(body)
		}
	}
}

func fillParam(into, read reflect.Value) {
	param, optional := into.Addr().Interface().(optionalParam)
	if !optional {
		into.Set(read)
		return
	}
	if !read.IsNil() {
		param.Receiver().Set(read.Elem())
		param.OnParamSet(true, read.Elem().Interface())
	}
}

// QueryOf is the query type that today's decoder compiles for an input: its query fields alone, those
// of an embedded struct included, with the decoder's tags in place of Huma's. A list that Huma reads
// from repeated keys (explode) is the decoder's plain list, and each other one its comma list. The
// limit and the offset keep no tag but their key, since the decoder holds them to the list's bounds.
func QueryOf[I any]() reflect.Type {
	var fields []reflect.StructField
	for _, field := range reflect.VisibleFields(reflect.TypeFor[I]()) {
		if field.Tag.Get("query") == "" || !field.IsExported() {
			continue
		}
		field.Tag = decoderTag(field)
		if param, optional := reflect.New(field.Type).Interface().(optionalParam); optional {
			field.Type = reflect.PointerTo(param.Receiver().Type())
		}
		field.Index, field.Offset = nil, 0
		fields = append(fields, field)
	}
	return reflect.StructOf(fields)
}

var decoderTags = [][2]string{
	{"enum", "enum"}, {"closedset", "closedset"}, {"renders", "renders"}, {"required", "required"},
	{"default", "default"}, {"minimum", "min"}, {"maximum", "max"},
}

func decoderTag(field reflect.StructField) reflect.StructTag {
	key, options, _ := strings.Cut(field.Tag.Get("query"), ",")
	if field.Type.Kind() == reflect.Slice && !slices.Contains(strings.Split(options, ","), "explode") {
		return reflect.StructTag(fmt.Sprintf("query:%q", key+",comma")) + restOfTag(field)
	}
	if key == "limit" || key == "offset" {
		return reflect.StructTag(fmt.Sprintf("query:%q", key))
	}
	return reflect.StructTag(fmt.Sprintf("query:%q", key)) + restOfTag(field)
}

func restOfTag(field reflect.StructField) reflect.StructTag {
	var rest strings.Builder
	for _, names := range decoderTags {
		if value, given := field.Tag.Lookup(names[0]); given {
			fmt.Fprintf(&rest, " %s:%q", names[1], value)
		}
	}
	return reflect.StructTag(rest.String())
}
