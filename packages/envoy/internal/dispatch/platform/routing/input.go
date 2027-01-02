package routing

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

// Chain is what the policy layer knows of a request beside its parameters and its body. An input
// embeds it, and the binding fills it before the handler runs. It has no Resolve: Huma calls the
// outermost Resolve of an input alone, so an input's own would hide it. A Resolve asks the context for
// the request (RequestOf).
type Chain struct{ request *Request }

func (chain *Chain) of() *Request {
	if chain.request == nil {
		panic("routing: an input's Chain is filled as its handler begins; a Resolve asks its context for the request (routing.RequestOf)")
	}
	return chain.request
}

func (chain *Chain) Callers() Callers { return chain.of().Callers }

// Owner is what the request works on, as the server decided it by the owner keys that the operation's
// policy states. It panics where the policy states none.
func (chain *Chain) Owner() DecidedOwner {
	owner := chain.of().Owner
	if owner == nil {
		panic("routing: the handler asks for the owner of its request, and the policy of its operation states no owner keys")
	}
	return *owner
}

// Version is the version of the API that the request was sent to, 1 or 2.
func (chain *Chain) Version() int { return chain.of().Version }

// Address is the request's URL as it was sent.
func (chain *Chain) Address() *url.URL { return chain.of().address }

// Page is the page that the request asks for of a list whose policy declares its orders (Policy.Orders): its
// rows are read from behind Page.After, and keyset.Cut gives the address of the next page. It is nil where
// the query names its page in the list's own form (Policy.OwnPage).
func (chain *Chain) Page() *keyset.Page { return chain.of().Page }

// Raw is the request's body as it was sent. Where Huma reads an upload that is a form, it is the form's
// fields as one JSON object.
func (chain *Chain) Raw() []byte { return chain.of().Raw }

// MediaType is the body's media type without its parameters, and empty where the request has no body.
func (chain *Chain) MediaType() string { return chain.of().MediaType }

// Members are the body's top-level members as the request sent them, so a handler can tell a member
// that is null from one that is absent.
func (chain *Chain) Members() map[string]json.RawMessage {
	request := chain.of()
	if request.Members == nil && len(request.Raw) > 0 {
		_ = json.Unmarshal(request.Raw, &request.Members)
	}
	return request.Members
}

// ReadInput is the module's own read of a request that its binding's input reader reads
// (WithInputReader), made when the handler asks, so its refusal comes after each one the handler
// gives before.
func (chain *Chain) ReadInput() (any, error) {
	if chain.of().ReadInput == nil {
		return nil, errors.New("the operation's request is read before its handler, and its binding has no input reader")
	}
	return chain.of().ReadInput()
}

// PastTime is the key as_of of a read that answers a past time (AsOfAnswers), which the input of one
// embeds. The policy layer checks the time and reads at it (asof.CutFrom), and Huma would refuse a key that no
// field declares.
type PastTime struct {
	AsOf string `query:"as_of"`
}

// Optional is a query key or a header that the request can leave out. Set says that the request gave
// it, with an empty value too where the field's tag allows one (allowEmptyValue:"true"). An input takes
// it where a row's query has a pointer, which Huma refuses as a parameter.
type Optional[T any] struct {
	Value T
	Set   bool
}

func (optional *Optional[T]) Receiver() reflect.Value {
	return reflect.ValueOf(&optional.Value).Elem()
}

func (optional *Optional[T]) OnParamSet(set bool, _ any) { optional.Set = set }

func (Optional[T]) Schema(registry huma.Registry) *huma.Schema {
	return registry.Schema(reflect.TypeFor[T](), true, "")
}

func (optional *Optional[T]) optionalParts() (set *bool, value reflect.Value) {
	return &optional.Set, optional.Receiver()
}

// optionalParameter is an Optional of any type.
type optionalParameter interface {
	optionalParts() (set *bool, value reflect.Value)
}

// inputField is one parameter of an input: the field whose tag names it, and its index in the input.
type inputField struct {
	name    string
	explode bool
	index   []int
	field   reflect.StructField
}

// inputShape is what an input type states, in Huma's own tags: its path values, its query keys and its
// headers, and the places of its body, of an upload's file and of each embedded Chain. query is the type that the server's decoder reads the query into, and nil where the
// input has no key. resolver is a type of the input, or its body's, whose Resolve Huma calls, or nil.
type inputShape struct {
	path, keys, headers []inputField
	body, file          []int
	bodyRequired        bool
	chains              [][]int
	bodyType, query     reflect.Type
	resolver            reflect.Type
}

// shapeOf reads input. byModule says that the operation's module reads its request, so that the type of
// the query keeps the module's own tags for the document (UndecodedQueryParameters).
func shapeOf(input reflect.Type, byModule bool) (inputShape, error) {
	var shape inputShape
	if input.Kind() != reflect.Struct {
		return shape, fmt.Errorf("its input %s is no struct", input)
	}
	shape.noteResolver(input)
	if err := shape.collect(input, nil); err != nil {
		return shape, err
	}
	for _, parameters := range [][]inputField{shape.path, shape.keys, shape.headers} {
		for index, parameter := range parameters {
			if slices.ContainsFunc(parameters[:index], func(other inputField) bool { return other.name == parameter.name }) {
				return shape, fmt.Errorf("its input %s names the parameter %q twice", input, parameter.name)
			}
		}
	}
	if hidden := hiddenResolve(input); hidden != nil {
		return shape, fmt.Errorf("the Resolve of %s inside its input %s would never run, since Huma calls the outermost one alone", hidden, input)
	}
	query, err := shape.decoderQuery(byModule)
	shape.query = query
	return shape, err
}

func (shape *inputShape) collect(typ reflect.Type, at []int) error {
	for position := range typ.NumField() {
		field, index := typ.Field(position), append(slices.Clone(at), position)
		refuse := func(format string, args ...any) error {
			return fmt.Errorf("the field %s of its input's %s %s", field.Name, typ, fmt.Sprintf(format, args...))
		}
		switch {
		case field.Anonymous && field.Type == reflect.TypeFor[Chain]():
			shape.chains = append(shape.chains, index)
			continue
		case field.Anonymous:
			if field.Type.Kind() != reflect.Struct || !field.IsExported() {
				return refuse("is embedded, and Huma passes over an embedded type that is no struct or whose name is not exported")
			}
			shape.noteResolver(field.Type)
			if err := shape.collect(field.Type, index); err != nil {
				return err
			}
			continue
		case !field.IsExported():
			continue
		}
		into, tag := shape.parameters(field)
		switch {
		case into != nil:
			name, option, _ := strings.Cut(tag, ",")
			if option != "" && (option != "explode" || into != &shape.keys || field.Type.Kind() != reflect.Slice) {
				return refuse("has the tag option %q: an input takes explode alone, on a list of the query", option)
			}
			if name == "session" && into == &shape.keys {
				return refuse("is the key session, which every route takes beside its own keys")
			}
			_, defaults := field.Tag.Lookup("default")
			switch {
			case into == &shape.path && parameterType(field.Type) != field.Type:
				return refuse("is a path value, which each request gives: it is no routing.Optional")
			case defaults && into != &shape.keys:
				return refuse("has a default tag, which a key of the query alone takes: Huma would give it for a false or a 0 that the request sent")
			case defaults && field.Tag.Get("allowEmptyValue") == "true":
				return refuse("has a default, and allowEmptyValue too: the handler could not tell a key with no value from one that is left out")
			}
			within(field.Type, shape.noteResolver)
			*into = append(*into, inputField{name: name, explode: option != "", index: index, field: field})
		case field.Name == "Body":
			if _, defaults := field.Tag.Lookup("default"); defaults {
				return refuse("has a default tag: a body that the request can leave out is a pointer")
			}
			shape.body, shape.bodyType, shape.bodyRequired = index, field.Type, field.Tag.Get("required") == "true"
			member := ""
			within(field.Type, func(typ reflect.Type) {
				shape.noteResolver(typ)
				for index := 0; typ.Kind() == reflect.Struct && index < typ.NumField(); index++ {
					if _, given := typ.Field(index).Tag.Lookup("default"); given {
						member = typ.Field(index).Name
					}
				}
			})
			if member != "" {
				return refuse("holds the member %s with a default tag: Huma would give it for a false or a 0 that the request sent, so the handler gives a default", member)
			}
		case field.Name == "RawBody":
			return refuse("is a body that no reader fills yet: build it with the first operation that takes one")
		case field.Type == reflect.TypeFor[UploadFile]():
			shape.file = index
		case field.Tag.Get("cookie") != "" || field.Tag.Get("form") != "":
			return refuse("is a cookie or a form's field, which no reader fills")
		case holdsParameters(field.Type):
			return refuse("holds parameters, which a reader finds in an embedded struct alone")
		}
	}
	return nil
}

func (shape *inputShape) parameters(field reflect.StructField) (into *[]inputField, tag string) {
	for _, source := range []struct {
		tag  string
		into *[]inputField
	}{{"path", &shape.path}, {"query", &shape.keys}, {"header", &shape.headers}} {
		if tag := field.Tag.Get(source.tag); tag != "" {
			return source.into, tag
		}
	}
	return nil, ""
}

// within calls visit with typ and with each type that JSON of it can hold, once each.
func within(typ reflect.Type, visit func(reflect.Type)) {
	seen := map[reflect.Type]bool{}
	var enter func(reflect.Type)
	enter = func(typ reflect.Type) {
		if seen[typ] {
			return
		}
		seen[typ] = true
		visit(typ)
		switch typ.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			enter(typ.Elem())
		case reflect.Struct:
			for index := range typ.NumField() {
				if field := typ.Field(index); field.IsExported() || field.Anonymous {
					enter(field.Type)
				}
			}
		}
	}
	enter(typ)
}

func holdsParameters(typ reflect.Type) bool {
	var shape inputShape
	return typ.Kind() == reflect.Struct && slices.ContainsFunc(reflect.VisibleFields(typ), func(field reflect.StructField) bool {
		into, _ := shape.parameters(field)
		return into != nil
	})
}

func (shape inputShape) key(name string) (inputField, bool) {
	at := slices.IndexFunc(shape.keys, func(key inputField) bool { return key.name == name })
	if at < 0 {
		return inputField{}, false
	}
	return shape.keys[at], true
}

// chain gives input its Chain, and the file of an upload, which the chain reads for either reader.
func (shape inputShape) chain(input reflect.Value, request *Request) {
	for _, index := range shape.chains {
		input.FieldByIndex(index).Set(reflect.ValueOf(Chain{request: request}))
	}
	if shape.file != nil && request.File != nil {
		input.FieldByIndex(shape.file).Set(reflect.ValueOf(*request.File))
	}
}

// parameterType is the type of a parameter's value.
func parameterType(typ reflect.Type) reflect.Type {
	if optional, ok := reflect.New(typ).Interface().(optionalParameter); ok {
		_, value := optional.optionalParts()
		return value.Type()
	}
	return typ
}

// fits says why the input's path values are not those of path, or nil.
func (shape inputShape) fits(path string) error {
	wildcards := PatternWildcards(path)
	for _, value := range shape.path {
		if !slices.Contains(wildcards, value.name) {
			return fmt.Errorf("its input reads the path value %s, which the path does not hold", value.name)
		}
	}
	for _, name := range wildcards {
		if !slices.ContainsFunc(shape.path, func(value inputField) bool { return value.name == name }) {
			return fmt.Errorf("its path holds {%s}, which no field of its input reads", name)
		}
	}
	return nil
}

// requestBody is the body that the input's type and form state together.
func (shape inputShape) requestBody(form BodyForm) (RequestBody, error) {
	body := RequestBody{
		Kind: form.Kind, Arms: form.Arms, Optional: form.Optional,
		TextChecked: form.TextChecked, Sensitive: form.Sensitive, WritesContent: form.WritesContent,
	}
	union := form.Kind == BodyStateUnion || form.Kind == BodyKindUnion
	switch typ := shape.bodyType; {
	case union && (typ == nil || typ.Kind() != reflect.Interface || len(form.Arms) == 0):
		return body, errors.New("its body is a union, which has arms, and its input's Body holds one of them as an any")
	case union:
		return body, nil
	case form.Kind != BodyNone || form.Arms != nil || form.Optional:
		return body, errors.New("its Body states a kind, arms or Optional, which only a union does: the input's Body field gives the type of any other, and is a pointer where the request can leave it out")
	case typ == nil && shape.file != nil:
		body.Kind = BodyUpload
		return body, nil
	case typ == nil:
		return body, nil
	case typ.Kind() == reflect.Interface:
		return body, errors.New("its input's Body is an any, and its Body states no arms, so nothing gives the type of its JSON")
	default:
		body.Kind = BodyJSON
		if shape.file != nil {
			body.Kind = BodyUpload
		}
		if typ.Kind() == reflect.Pointer {
			typ, body.Optional = typ.Elem(), !shape.bodyRequired
		}
		body.Type = reflect.Zero(typ).Interface()
		return body, nil
	}
}

// readBy says why the reader of facts, an operation at a version, cannot read the input there, or nil.
func (shape inputShape) readBy(facts OperationFacts) error {
	byHuma := facts.Reader == ReadByHuma || facts.Policy.Undecoded && !facts.ServedBefore
	if shape.resolver != nil && !byHuma {
		return fmt.Errorf("%s has a Resolve, which only Huma calls, and Huma does not read its request here: check the body in its ValidateJSONBody, and the rest in the handler", shape.resolver)
	}
	read := shape.readByDecoder
	switch {
	case byHuma:
		read = shape.readByHuma
	case facts.Reader == ReadByModule:
		return shape.textAlone()
	}
	if err := shape.agrees(facts.Policy); err != nil {
		return err
	}
	return read(facts)
}

// agrees says why Huma could not read the input as policy and the handler take it, or nil. The server's
// decoder is held to it too, though it reads a past time, a page's bounds and the owner keys from the
// policy, so that a module has nothing to change on the day when Huma reads its requests.
func (shape inputShape) agrees(policy Policy) error {
	for _, parameter := range slices.Concat(shape.path, shape.keys, shape.headers) {
		typ := parameter.field.Type
		_, defaults := parameter.field.Tag.Lookup("default")
		switch {
		case typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Bool:
			return fmt.Errorf("its parameter %s is a %s, of which Huma reads no value", parameter.name, typ)
		case defaults && parameterType(typ) != typ:
			return fmt.Errorf("its parameter %s is an Optional with a default, so it would never be absent", parameter.name)
		case defaults && shape.resolver != nil && shape.body != nil:
			return fmt.Errorf("its parameter %s has a default, and %s a Resolve: beside a body, a Resolve sees the default where the request said 0 or false, so the handler gives the default or makes the check", parameter.name, shape.resolver)
		}
	}
	if slices.ContainsFunc(shape.headers, func(header inputField) bool { return strings.EqualFold(header.name, "Accept") }) {
		return errors.New("its input reads the header Accept, in which Huma finds the format of the JSON that it writes: read it from the request (routing.RequestOf), in its Headers")
	}
	if _, pages := shape.key("page_token"); pages && len(policy.Orders) == 0 && policy.OwnPage == nil {
		return errors.New("its query takes page_token, and its policy declares no order that a page follows")
	}
	if _, takes := shape.key("as_of"); takes != (policy.Read.AsOf == AsOfAnswers) {
		return fmt.Errorf("its query takes as_of: %t, and its policy's Read answers a past time: %t (an input takes as_of from routing.PastTime)", takes, !takes)
	}
	if err := shape.takesOwner(policy.Owner); err != nil {
		return err
	}
	if len(policy.Orders) > 0 {
		if err := shape.namesItsPage(); err != nil {
			return err
		}
	}
	return shape.boundsPages(policy.List)
}

func (shape inputShape) takesOwner(owner OwnerKeys) error {
	if owner.In != PartQuery {
		return nil
	}
	for _, named := range owner.Keys {
		key, declared := shape.key(named.Name)
		if !declared {
			return fmt.Errorf("its owner key %s is no field of its query", named.Name)
		}
		if !named.HandlerChecks && parameterType(key.field.Type).Kind() != reflect.String {
			return fmt.Errorf("its owner key %s holds no single text in its query", named.Name)
		}
		if _, given := key.field.Tag.Lookup("default"); given {
			return fmt.Errorf("its owner key %s has a default, so the input of a request that names another owner would hold two", named.Name)
		}
	}
	return nil
}

// namesItsPage says why the server could not open the page that a query names, in one of the orders of its
// list, or nil.
func (shape inputShape) namesItsPage() error {
	if limit, limits := shape.key("limit"); limits && limit.field.Type.Kind() != reflect.Int {
		return fmt.Errorf("its limit is a %s, and a page counts its rows in an int", limit.field.Type)
	}
	sort, sorts := shape.key("sort")
	if !sorts {
		return nil
	}
	fallback, defaults := sort.field.Tag.Lookup("default")
	switch typ := sort.field.Type; {
	case typ == querySortType():
		fallback = strings.TrimPrefix(fallback, "-")
	case typ.Kind() != reflect.String:
		return fmt.Errorf("its sort is a %s, and an order has a name", typ)
	}
	if !defaults {
		return errors.New("its sort has no default, which is the order of a request that names none")
	}
	if !slices.Contains(strings.Split(sort.field.Tag.Get("enum"), ","), fallback) {
		return fmt.Errorf("its sort has the default %q, which its enum does not hold", fallback)
	}
	return nil
}
