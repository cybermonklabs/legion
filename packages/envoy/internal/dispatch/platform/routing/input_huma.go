package routing

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// complete gives input what Huma does not read: the chain's own, and that a key was given with an
// empty value. Once Huma has read a body, it gives a key its default where the query said 0 or false, and
// complete puts that value back. It refuses the body where the body's own check does (JSONBodyValidator), which the
// server's decoder asks where that reads the request.
//
// It reads the body where the request picks its schema (picked).
func (shape inputShape) complete(input reflect.Value, request *Request, picked *pickedBody) error {
	shape.chain(input, request)
	var given url.Values
	for _, key := range shape.keys {
		field := input.FieldByIndex(key.index)
		optional, isOptional := field.Addr().Interface().(optionalParameter)
		_, defaults := key.field.Tag.Lookup("default")
		if !isOptional && !defaults {
			continue
		}
		if given == nil {
			given = request.address.Query()
		}
		switch {
		case isOptional:
			set, _ := optional.optionalParts()
			*set = given.Has(key.name)
		case given.Has(key.name) && saysZero(field, given.Get(key.name)):
			field.SetZero()
		}
	}
	if shape.body == nil || len(request.Raw) == 0 {
		return nil
	}
	body := input.FieldByIndex(shape.body)
	if picked != nil {
		if err := picked.read(body, request); err != nil {
			return err
		}
		if body.Kind() == reflect.Interface {
			held := reflect.New(body.Elem().Type())
			held.Elem().Set(body.Elem())
			body = held
		}
	}
	if body.Kind() != reflect.Pointer {
		body = body.Addr()
	}
	if validator, ok := body.Interface().(JSONBodyValidator); ok {
		return validator.ValidateJSONBody(request.Raw)
	}
	return nil
}

// rendering is the key of a list's query that names what each row holds, with the members that render
// each listed row, and false where the list has none.
func (shape inputShape) rendering() (include inputField, renders []string, has bool) {
	for _, key := range shape.keys {
		if members, tagged := key.field.Tag.Lookup("renders"); tagged {
			return key, strings.Split(members, ","), true
		}
	}
	return inputField{}, nil, false
}

// boundRenderedPage holds the page to its lower bound where the query names a member that renders each
// listed row.
func (shape inputShape) boundRenderedPage(policy Policy, input reflect.Value, request *Request) error {
	key, renders, has := shape.rendering()
	if !has {
		return nil
	}
	named := input.FieldByIndex(key.index)
	include := make([]string, named.Len())
	for index := range include {
		include[index] = named.Index(index).String()
	}
	limit, _ := shape.key("limit")
	if refusal := holdRenderedPage(renders, include, input.FieldByIndex(limit.index), request.address.Query().Has("limit"), policy.List); refusal != nil {
		return apicode.RefuseInput("limit", apicode.InvalidInput, "%s", refusal.Message)
	}
	return nil
}

// openPage opens the page that the query of a list names, in the order of its sort.
func (shape inputShape) openPage(policy Policy, input reflect.Value, request *Request) (err error) {
	if len(policy.Orders) == 0 {
		return nil
	}
	order := policy.Orders[0]
	if sort, sorts := shape.key("sort"); sorts {
		given, known := input.FieldByIndex(sort.index).String(), false
		name, descending := strings.CutPrefix(given, "-")
		if order, known = OrderNamed(policy.Orders, QuerySort{Field: name, Descending: descending}); !known {
			return fmt.Errorf("the list has no order for the sort %q that Huma read", given)
		}
	}
	limit, _ := shape.key("limit")
	request.Page, err = request.OpenPage(policy.OwnPage, order, int(input.FieldByIndex(limit.index).Int()))
	return err
}

// saysZero says that a query's text is the zero value of field's type.
func saysZero(field reflect.Value, text string) bool {
	switch {
	case field.Kind() == reflect.Bool:
		return text == "false"
	case field.CanInt(), field.CanUint(), field.CanFloat():
		number, err := strconv.ParseFloat(text, 64)
		return err == nil && number == 0
	}
	return false
}

// passedOver is the refusal of what Huma reads past without a word, or reads otherwise than the server's
// decoder: a query that cannot be read, a key that the operation does not declare, a key given twice, a
// key with no value, 1 or T for true, and text that Dispatch cannot store. A list that commas split
// can hold an empty text, and the address of its next page then gives that member a key with no value.
func (shape inputShape) passedOver(request *http.Request, session bool) error {
	refuse := func(input, format string, args ...any) error {
		return apicode.RefuseInput(input, apicode.InvalidInput, format, args...)
	}
	given, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		return refuse("", "the query cannot be read: %v", err)
	}
	for _, name := range slices.Sorted(maps.Keys(given)) {
		key, declared := shape.key(name)
		if !declared && (name != "session" || !session) {
			return shape.undeclared(name, session)
		}
		if values := given[name]; len(values) > 1 && (!declared || key.field.Type.Kind() != reflect.Slice) {
			return refuse(name, "the query parameter %s is given %d times; it takes one value", name, len(values))
		}
		for _, value := range given[name] {
			switch {
			case value == "" && declared && key.field.Tag.Get("allowEmptyValue") != "true" && (key.explode || len(given[name]) == 1):
				return refuse(name, "the query parameter %s is given with no value", name)
			case declared && parameterType(key.field.Type).Kind() == reflect.Bool && value != "true" && value != "false":
				return refuse(name, "the query parameter %s takes true or false", name)
			case !text.Storable(value):
				return refuse(name, "the query parameter %s holds %s", name, unstorable(value))
			}
		}
	}
	for _, value := range shape.path {
		if given := request.PathValue(value.name); !text.Storable(given) {
			return refuse(value.name, "the path's %s holds %s", value.name, unstorable(given))
		}
	}
	for _, header := range shape.headers {
		if given := request.Header.Get(header.name); !text.Storable(given) {
			return refuse(header.name, "the header %s holds %s", header.name, unstorable(given))
		}
	}
	return nil
}

func (shape inputShape) undeclared(name string, session bool) error {
	declared := make([]string, 0, len(shape.keys)+1)
	for _, key := range shape.keys {
		declared = append(declared, key.name)
	}
	if session {
		declared = append(declared, "session")
	}
	slices.Sort(declared)
	return &QueryKeyUnknownError{Key: name, Declared: declared}
}

const aNulCharacter = "a NUL character, which Dispatch cannot store"

func unstorable(value string) string {
	if strings.IndexByte(value, 0) >= 0 {
		return aNulCharacter
	}
	return "a byte that is not UTF-8, which Dispatch cannot store"
}

func resolves(typ reflect.Type) bool {
	pointer := reflect.PointerTo(typ)
	return pointer.Implements(reflect.TypeFor[huma.Resolver]()) || pointer.Implements(reflect.TypeFor[huma.ResolverWithPath]())
}

func (shape *inputShape) noteResolver(typ reflect.Type) {
	if resolves(typ) {
		shape.resolver = typ
	}
}

// hiddenResolve is a struct inside input whose Resolve Huma would not call, or nil.
func hiddenResolve(input reflect.Type) reflect.Type {
	if resolves(input) {
		if declaring := declaringResolve(input); len(declaring) > 1 {
			return declaring[len(declaring)-1]
		}
		return nil
	}
	for index := range input.NumField() {
		if field := input.Field(index); field.Anonymous {
			if hidden := hiddenResolve(field.Type); hidden != nil {
				return hidden
			}
		}
	}
	return nil
}

// declaringResolve is each struct of input, outermost first, that declares a Resolve and does not only
// have the one of a struct that it embeds. Reflection does not tell the two apart, and the
// runtime does: the compiler writes the method that an embedded struct gives.
func declaringResolve(input reflect.Type) []reflect.Type {
	var declaring []reflect.Type
	for _, receiver := range []reflect.Type{input, reflect.PointerTo(input)} {
		method, has := receiver.MethodByName("Resolve")
		if !has {
			continue
		}
		entry := runtime.FuncForPC(method.Func.Pointer())
		file, _ := entry.FileLine(entry.Entry())
		name, _, _ := strings.Cut(input.Name(), "[")
		symbol := strings.ReplaceAll(entry.Name(), "[...]", "")
		if file != "<autogenerated>" && (strings.HasSuffix(symbol, "."+name+".Resolve") || strings.HasSuffix(symbol, ".(*"+name+").Resolve")) {
			declaring = append(declaring, input)
		}
		break
	}
	for index := range input.NumField() {
		if field := input.Field(index); field.Anonymous && field.Type.Kind() == reflect.Struct {
			declaring = append(declaring, declaringResolve(field.Type)...)
		}
	}
	return declaring
}

func (shape inputShape) readByHuma(facts OperationFacts) error {
	switch {
	case facts.Policy.Versions != OnlyV2 && facts.Policy.Versions != OnlyInternal && !facts.HumaReadsV2:
		return errors.New("its policy says neither OnlyV2 nor OnlyInternal, and nothing served its address before: /api/v1 has none of the codes that Huma's refusals take, so a new address is /api/v2's alone or /api/internal's alone")
	case facts.Policy.Undecoded:
		return errors.New("its policy states Undecoded, which only an address that was served before takes")
	case facts.Generated:
		return errors.New("it is generated, and its handler takes what the server's decoder read")
	case facts.Huma.RequestBody != nil:
		return errors.New("it states a request body beside its input's, and Huma checks the input's alone")
	case facts.Body.Kind == BodyUpload:
		return errors.New("its body is an upload, which Huma reads from a RawBody huma.MultipartFormFiles[T]: no operation takes that yet, so build it with the first that does")
	}
	for _, parameter := range slices.Concat(shape.path, shape.keys, shape.headers) {
		typ := parameter.field.Type
		if typ.Kind() == reflect.Pointer || typ == querySortType() || reflect.PointerTo(typ).Implements(queryFilterPartsType()) {
			return fmt.Errorf("its parameter %s is a %s, which Huma does not read: one that the request can leave out is a routing.Optional, and a sort is a string with its orders in an enum tag", parameter.name, typ)
		}
	}
	return QueryKeys(shape.query).CheckOrders(facts.Policy.Orders)
}

// boundsPages says why the bounds of the page that the query names are not the policy's, or nil.
func (shape inputShape) boundsPages(bounds ListBounds) error {
	least, fallback, most := bounds.Limits()
	wanted := []struct {
		key, tag string
		want     int
	}{{"limit", "minimum", least}, {"limit", "default", fallback}, {"limit", "maximum", most}, {"offset", "minimum", 0}}
	for _, bound := range wanted {
		key, given := shape.key(bound.key)
		if !given || bounds.Whole && bound.tag != "minimum" {
			continue
		}
		if first := key.field.Tag.Get("default"); bound.key == "offset" && first != "" && first != "0" {
			return fmt.Errorf("its offset has the default %q, and a page starts at the first row where the request names none", first)
		}
		if stated := key.field.Tag.Get(bound.tag); stated != strconv.Itoa(bound.want) {
			return fmt.Errorf("its %s has the %s %q, and its policy's List says %d", bound.key, bound.tag, stated, bound.want)
		}
	}
	return nil
}

// finishParameters states the parameters of operation, as Huma registered it, as the document states
// every other: with no null and no width of an integer, which no parameter has, with its description
// once, and with what Huma does not read of a query key's tags: the values of a closed set, which Huma
// then checks too, that a list is split at its commas, that a key can be empty, and the lower bound of a
// page whose rows are rendered.
func (shape inputShape) finishParameters(operation *huma.Operation, bounds ListBounds) {
	for _, parameter := range operation.Parameters {
		parameter.Schema.Description = ""
		for schema := parameter.Schema; schema != nil; schema = schema.Items {
			schema.Nullable = false
			if schema.Type == huma.TypeInteger {
				schema.Format = ""
			}
		}
	}
	for _, key := range shape.keys {
		at := slices.IndexFunc(operation.Parameters, func(parameter *huma.Param) bool {
			return parameter.In == "query" && parameter.Name == key.name
		})
		parameter := operation.Parameters[at]
		if parameter.Schema.Type != huma.TypeArray || key.explode {
			parameter.Explode = nil
		}
		if values, listed := listedSet(key.field, 2); listed {
			*parameter.Schema = *listing(parameter.Schema, values)
			parameter.Schema.PrecomputeMessages()
		}
		parameter.Extensions = map[string]any{}
		if parameter.Schema.Type == huma.TypeArray && !key.explode {
			parameter.Extensions["x-comma-list"] = true
		}
		if key.field.Tag.Get("allowEmptyValue") == "true" {
			parameter.Extensions["allowEmptyValue"] = true
		}
		if _, renders, has := shape.rendering(); has && key.name == "limit" {
			parameter.Description = strings.TrimSpace(parameter.Description + " " + IncludedPageText(bounds, renders) + RendersEachRowText(renders) + ".")
		}
	}
}
