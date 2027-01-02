package routing

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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

// Raw is the request's body as it was sent.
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
			if into == &shape.path && parameterType(field.Type) != field.Type {
				return refuse("is a path value, which each request gives: it is no routing.Optional")
			}
			*into = append(*into, inputField{name: name, explode: option != "", index: index, field: field})
		case field.Name == "Body":
			shape.body, shape.bodyType = index, field.Type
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

// decoderQuery is the query of the input in the decoder's own form (CompileQuery), in the order of
// keys. Huma splits a list at its commas unless it has explode, and the decoder does so only where the tag
// says comma. A page's bounds stand in the policy for the decoder (ListBounds), and in the type for Huma.
func (shape *inputShape) decoderQuery(byModule bool) (reflect.Type, error) {
	if len(shape.keys) == 0 {
		return nil, nil
	}
	fields, names := make([]reflect.StructField, len(shape.keys)), map[string]bool{}
	for position, key := range shape.keys {
		given, typ := key.field.Tag, key.field.Type
		tags := []string{"query", key.name}
		if typ.Kind() == reflect.Slice && !key.explode && !byModule {
			tags[1] += ",comma"
		}
		switch {
		case byModule:
		case key.name == "limit" || key.name == "offset":
			tags = append(tags, "default", "")
		case key.name == "sort" && typ.Kind() == reflect.String:
			values := strings.Split(given.Get("enum"), ",")
			sortable := sortNames(values)
			for _, name := range sortable {
				if !slices.Contains(values, name) || !slices.Contains(values, "-"+name) {
					return nil, fmt.Errorf("its sort lists %q: its enum tag names each order twice, as name and as -name, since a list is read in both directions", values)
				}
			}
			typ, tags = querySortType(), append(tags, "enum", strings.Join(sortable, ","))
		default:
			// The order is fixed, since the type of two structs is one only where their tags are.
			for _, bound := range [][2]string{{"minimum", "min"}, {"maximum", "max"}} {
				if stated, bounded := given.Lookup(bound[0]); bounded {
					tags = append(tags, bound[1], stated)
				}
			}
		}
		name := key.field.Name
		if names[name] {
			name += strconv.Itoa(position)
		}
		names[name] = true
		// A tag is looked up by its first place, so these stand before the field's own.
		var tag strings.Builder
		for index := 0; index < len(tags); index += 2 {
			fmt.Fprintf(&tag, "%s:%q ", tags[index], tags[index+1])
		}
		fields[position] = reflect.StructField{Name: name, Type: typ, Tag: reflect.StructTag(tag.String()) + given}
	}
	return reflect.StructOf(fields), nil
}

func sortNames(values []string) []string {
	var names []string
	for _, name := range values {
		if name = strings.TrimPrefix(name, "-"); !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

func (shape inputShape) key(name string) (inputField, bool) {
	at := slices.IndexFunc(shape.keys, func(key inputField) bool { return key.name == name })
	if at < 0 {
		return inputField{}, false
	}
	return shape.keys[at], true
}

// fill gives input what the chain's decoder read of the request.
func (shape inputShape) fill(input reflect.Value, request *Request) error {
	shape.chain(input, request)
	for _, value := range shape.path {
		input.FieldByIndex(value.index).SetString(request.PathValue(value.name))
	}
	for _, header := range shape.headers {
		given := request.Headers.Values(header.name)
		if len(given) == 0 {
			continue
		}
		into := input.FieldByIndex(header.index)
		if optional, ok := into.Addr().Interface().(optionalParameter); ok {
			set, value := optional.optionalParts()
			*set, into = true, value
		}
		into.SetString(given[0])
	}
	if request.Query != nil {
		read := reflect.ValueOf(request.Query)
		if read.Type() != shape.query {
			panic(fmt.Sprintf("the decoder read a query of %s, and the operation's is %s", read.Type(), shape.query))
		}
		for position, key := range shape.keys {
			into, value := input.FieldByIndex(key.index), read.Field(position)
			if sort, ok := value.Interface().(QuerySort); ok && into.Kind() == reflect.String {
				into.SetString(map[bool]string{true: "-"}[sort.Descending] + sort.Field)
				continue
			}
			into.Set(value)
		}
	}
	if shape.file != nil && request.File != nil {
		input.FieldByIndex(shape.file).Set(reflect.ValueOf(*request.File))
	}
	if shape.body == nil || request.Body == nil {
		return nil
	}
	into, value := input.FieldByIndex(shape.body), reflect.ValueOf(request.Body)
	switch {
	case into.Kind() != reflect.Pointer:
		into.Set(value)
	case len(request.Raw) > 0:
		into.Set(reflect.New(into.Type().Elem()))
		into.Elem().Set(value)
	}
	return nil
}

// complete gives input what Huma does not read: the chain's own, and that a key was given with an
// empty value. Once Huma has read a body, it gives a key its default where the query said 0 or false, and
// complete puts that value back; a Resolve, which runs before, sees the default. It refuses the body where the body's own check does (JSONBodyValidator), which the
// server's decoder asks where that reads the request.
func (shape inputShape) complete(input reflect.Value, request *Request) error {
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
	if body.Kind() != reflect.Pointer {
		body = body.Addr()
	}
	if validator, ok := body.Interface().(JSONBodyValidator); ok {
		return validator.ValidateJSONBody(request.Raw)
	}
	return nil
}

// saysZero says that a query's text is the zero value of field's type.
func saysZero(field reflect.Value, text string) bool {
	switch {
	case field.Kind() == reflect.Bool:
		return text == "false"
	case field.Kind() == reflect.String:
		return text == ""
	case field.CanInt(), field.CanUint(), field.CanFloat():
		number, err := strconv.ParseFloat(text, 64)
		return err == nil && number == 0
	}
	return false
}

func (shape inputShape) chain(input reflect.Value, request *Request) {
	for _, index := range shape.chains {
		input.FieldByIndex(index).Set(reflect.ValueOf(Chain{request: request}))
	}
}

// passedOver is the refusal of what Huma reads past without a word, or reads otherwise than the server's
// decoder: a query that cannot be read, a key that the operation does not declare, a key given twice, a
// key with no value, 1 or T for true, and text that Dispatch cannot store.
func (shape inputShape) passedOver(ctx huma.Context, session bool) error {
	refuse := func(input, format string, args ...any) error {
		return apicode.RefuseInput(input, apicode.InvalidInput, format, args...)
	}
	request, _ := humago.Unwrap(ctx)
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
			return refuse(name, "%s is given %d times; it takes one value", name, len(values))
		}
		for _, value := range given[name] {
			switch {
			case value == "" && declared && key.field.Tag.Get("allowEmptyValue") != "true":
				return refuse(name, "%s is given with no value", name)
			case declared && parameterType(key.field.Type).Kind() == reflect.Bool && value != "true" && value != "false":
				return refuse(name, "%s takes true or false", name)
			case !text.Storable(value):
				return refuse(name, "%s holds %s", name, unstorable)
			}
		}
	}
	for _, value := range shape.path {
		if !text.Storable(ctx.Param(value.name)) {
			return refuse(value.name, "the path's %s holds %s", value.name, unstorable)
		}
	}
	for _, header := range shape.headers {
		if !text.Storable(ctx.Header(header.name)) {
			return refuse(header.name, "the header %s holds %s", header.name, unstorable)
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

const unstorable = "a NUL character or a byte that is not UTF-8, which Dispatch cannot store"

// parameterType is the type of a parameter's value.
func parameterType(typ reflect.Type) reflect.Type {
	if optional, ok := reflect.New(typ).Interface().(optionalParameter); ok {
		_, value := optional.optionalParts()
		return value.Type()
	}
	return typ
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
			typ, body.Optional = typ.Elem(), true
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
		return nil
	}
	if err := read(facts); err != nil {
		return err
	}
	return shape.agrees(facts.Policy)
}

// agrees says why the input states a past time, a page's bounds or the owner keys of its query otherwise
// than policy, or nil. The server's decoder reads the policy's alone. It is held to them too, so that a
// module has nothing to change on the day when Huma reads its requests.
func (shape inputShape) agrees(policy Policy) error {
	if _, takes := shape.key("as_of"); takes != (policy.Read.AsOf == AsOfAnswers) {
		return fmt.Errorf("its query takes as_of: %t, and its policy's Read answers a past time: %t (an input takes as_of from routing.PastTime)", takes, !takes)
	}
	if err := shape.takesOwner(policy.Owner); err != nil {
		return err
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

func (shape inputShape) readByHuma(facts OperationFacts) error {
	switch {
	case facts.Policy.Versions != OnlyV2:
		return errors.New("its policy does not say OnlyV2, and nothing served its address before: /api/v1 has none of the codes that Huma's refusals take, so a new address is /api/v2's alone")
	case facts.Policy.Undecoded:
		return errors.New("its policy states Undecoded, which only an address that was served before takes")
	case facts.Generated:
		return errors.New("it is generated, and its handler takes what the server's decoder read")
	case facts.Huma.Hidden:
		return errors.New("it is Hidden, and the document states each operation")
	case facts.Huma.RequestBody != nil:
		return errors.New("it states a request body beside its input's, and Huma checks the input's alone")
	case facts.Body.Arms != nil:
		return errors.New("its body is one of several types: give the input's Body one type with a Schema of its own, a oneOf, and an UnmarshalJSON")
	case facts.Body.Kind == BodyUpload:
		return errors.New("its body is an upload, which Huma reads from a RawBody huma.MultipartFormFiles[T]: no operation takes that yet, so build it with the first that does")
	}
	for _, parameter := range slices.Concat(shape.path, shape.keys, shape.headers) {
		typ := parameter.field.Type
		if typ.Kind() == reflect.Pointer || typ == querySortType() || reflect.PointerTo(typ).Implements(queryFilterPartsType()) {
			return fmt.Errorf("its parameter %s is a %s, which Huma does not read: one that the request can leave out is a routing.Optional, and a sort is a string with its orders in an enum tag", parameter.name, typ)
		}
		if typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Bool {
			return fmt.Errorf("its parameter %s is a %s, of which Huma reads no value", parameter.name, typ)
		}
		if _, given := parameter.field.Tag.Lookup("default"); given && parameterType(typ) != typ {
			return fmt.Errorf("its parameter %s is an Optional with a default, so it would never be absent", parameter.name)
		}
		if _, renders := parameter.field.Tag.Lookup("renders"); renders {
			return fmt.Errorf("its parameter %s renders each listed row, and only the server's decoder holds such a page to its bound", parameter.name)
		}
	}
	if slices.ContainsFunc(shape.headers, func(header inputField) bool { return strings.EqualFold(header.name, "Accept") }) {
		return errors.New("its input reads the header Accept, in which Huma finds the format of the JSON that it writes: read it from the Chain's Headers")
	}
	if err := QueryKeys(shape.query).CheckOrders(facts.Policy.Orders); err != nil {
		return err
	}
	if _, pages := shape.key("page_token"); pages && len(facts.Policy.Orders) == 0 && facts.Policy.OwnPage == nil {
		return errors.New("its query takes page_token, and its policy declares no order that a page follows")
	}
	return nil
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
		if stated := key.field.Tag.Get(bound.tag); stated != strconv.Itoa(bound.want) {
			return fmt.Errorf("its %s has the %s %q, and its policy's List says %d", bound.key, bound.tag, stated, bound.want)
		}
	}
	return nil
}

func (shape inputShape) readByDecoder(facts OperationFacts) error {
	for _, parameter := range slices.Concat(shape.path, shape.headers) {
		if parameterType(parameter.field.Type).Kind() != reflect.String {
			return fmt.Errorf("its parameter %s is a %s, and a path and a header give text alone where Huma does not read them", parameter.name, parameter.field.Type)
		}
	}
	if shape.query == nil {
		return nil
	}
	query, err := CompileQuery(shape.query)
	if err != nil {
		return fmt.Errorf("its query: %w", err)
	}
	return query.CheckOrders(facts.Policy.Orders)
}

// finishParameters states the parameters of operation, as Huma registered it, as the document states
// every other: with no null and no width of an integer, which no parameter has, with its description
// once, and with what Huma does not read of a query key's tags: the values of a closed set, which Huma then checks too, that a list
// is split at its commas, and that a key can be empty.
func (shape inputShape) finishParameters(operation *huma.Operation) {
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
	}
}
