package routing

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Operation is one route of a module in Huma's form: the Huma operation, with its unversioned
// path, its input and output types, and the facts that a route row holds beside it, which the policy
// layer, the decoder and both documents read. A declared operation is not changed again: each
// registration takes its own copy (Registration), since huma.Register writes into the operation it is
// given.
//
// I is an ordinary input of Huma's: a field with a path, query or header tag is a parameter, and Body
// the JSON body, which the request can leave out where it is a pointer. A field of type UploadFile is the
// file of an upload. An embedded struct gives its fields, and an embedded Chain what the policy layer
// knows of the request. A query key given with no value is refused where Huma reads, unless its tag says
// allowEmptyValue:"true", and taken where the server's decoder reads, unless its tag says "false".
//
// O is an ordinary output of Huma's: a field with a header tag, Status and Body. Huma.DefaultStatus is
// the status of its success: where it is 0, 200 with a Body and 204 without. An output whose Status is 0
// answers it.
//
// Policy is the declared policy; Declare fills what it leaves out from its module's defaults, and adds the
// refusal of a query key that I does not declare to an operation that /api/v1 does not serve. Body and
// Answers state what the two types cannot.
type Operation[I, O any] struct {
	Huma    huma.Operation
	Policy  Policy
	Body    BodyForm
	Answers AnswerForm

	module    string
	defaults  Policy
	generated bool
	shape     *inputShape
}

// BodyForm is what the input's type does not state of the body (RequestBody): the arms of a union with
// the kind of their choice and whether the request can leave it out, where the input's Body is an any;
// and, of each body, that the handler checks its text, that no log may hold it, and that an upload's
// bytes go into a document.
type BodyForm struct {
	Kind          BodyKind
	Arms          map[string]reflect.Type
	Optional      bool
	TextChecked   bool
	Sensitive     bool
	WritesContent bool
}

// AnswerForm is what the output's type does not state of the answers (AnswerSet). PassedOn describes each
// range of statuses, such as 2XX, that the answer passes on from another server: the document states the
// ranges in place of the status of the operation's success, so the output has neither a Body nor a header.
type AnswerForm struct {
	Headers            map[string]string
	Nullable           bool
	Advice             any
	OtherAdvice        []any
	Also, Refusals     []StatusBody
	Opaque             string
	OpaqueContentTypes []string
	NoETag, TaggedAtV1 string
	PassedOn           map[string]string
}

// Generated marks op as an operation whose handler code is generated; only it sets the mark.
func Generated[I, O any](op Operation[I, O]) Operation[I, O] {
	op.generated = true
	return op
}

// OperationRef names one operation: a module declares at most one operation for a method and an
// unversioned path. Path is under InternalRoot where the operation is served there alone, so a module can
// declare one operation for /api/v2 and another for its own programs at the same path.
type OperationRef struct {
	Method, Path string
}

// Ref is the operation's name within its module.
func (op Operation[I, O]) Ref() OperationRef {
	if op.Policy.Versions == OnlyInternal {
		return OperationRef{Method: op.Huma.Method, Path: InternalRoot + op.Huma.Path}
	}
	return OperationRef{Method: op.Huma.Method, Path: op.Huma.Path}
}

// OperationFacts is an operation without its Go types as type parameters, for the code that reads
// every operation of a set alike.
//
// Defaults are its module's defaults, which Policy already holds where the operation states none of
// its own; they are zero for an operation no set stores. Query, Body and Answers are what the
// operation's types and its forms state together, as the server's decoder and a route row read them:
// Query is a zero value of the decoder's own query type, which is made from the input's. ServedBefore
// says that the server served the operation's address before the operation took it over
// (Binding.AtServedAddress), HumaReadsV2 that its decoder gave the /api/v2 address of these up
// (Binding.HumaReadsV2), and Reader is who reads the request at the version that At placed the
// operation at. Register registers the operation of facts on an API that serves nothing, for the
// document: its handler answers nothing.
type OperationFacts struct {
	Ref      OperationRef
	Module   string
	Huma     huma.Operation
	Policy   Policy
	Defaults Policy
	Query    any
	Body     RequestBody
	Answers  AnswerSet

	Generated    bool
	ServedBefore bool
	HumaReadsV2  bool
	Reader       Reader

	Register func(api huma.API, facts OperationFacts)
}

// Reader is who reads the parameters and the body of an operation's requests at one version.
type Reader int

const (
	// ReadByHuma is an address that was not served before the operation, or that the decoder gave up
	// (Binding.HumaReadsV2): Huma reads and checks the input.
	ReadByHuma Reader = iota + 1
	// ReadByDecoder is an address that was: the server's decoder reads it, and answers as it did.
	ReadByDecoder
	// ReadByModule is a request that the binding's input reader reads (WithInputReader), when the handler
	// asks for it (Chain.ReadInput).
	ReadByModule
)

func (op Operation[I, O]) Facts() OperationFacts {
	if field := overwritten(op.Huma); field != "" {
		op.refuse(fmt.Errorf("its Huma states %s, which its types, its policy or the server state in its place", field))
	}
	shape := op.input()
	facts := OperationFacts{
		Ref: op.Ref(), Module: op.module, Huma: op.Huma, Policy: op.Policy, Defaults: op.defaults, Generated: op.generated,
		Register: func(api huma.API, facts OperationFacts) {
			register(api, facts, shape, func(context.Context, *I) (*O, error) { return nil, nil }, func(context.Context) (*O, error) { return nil, nil })
		},
	}
	if shape.query != nil {
		facts.Query = reflect.Zero(shape.query).Interface()
	}
	var err error
	if facts.Body, err = shape.requestBody(op.Body); err == nil {
		facts.Answers, err = op.answers()
	}
	if err == nil && op.Huma.RequestBody != nil && facts.Body.Kind == BodyNone && !op.Policy.Undecoded {
		err = errors.New("its Huma states a RequestBody, and nothing reads one: give the input a Body, or state Undecoded where the module reads the request")
	}
	if err != nil {
		op.refuse(err)
	}
	facts.Huma.DefaultStatus = facts.Answers.Status
	return facts
}

// overwritten is a field of operation that the binding and the document write themselves, whatever
// operation states, or "".
func overwritten(operation huma.Operation) string {
	if operation.RequestBody != nil && operation.RequestBody.Required {
		return "RequestBody.Required"
	}
	kept := huma.Operation{
		Method: operation.Method, Path: operation.Path, DefaultStatus: operation.DefaultStatus,
		RequestBody: operation.RequestBody, SkipValidateBody: operation.SkipValidateBody,
		Summary: operation.Summary, Description: operation.Description, Tags: operation.Tags, Deprecated: operation.Deprecated, ExternalDocs: operation.ExternalDocs,
	}
	stated, read := reflect.ValueOf(operation), reflect.ValueOf(kept)
	for index := range stated.NumField() {
		if !stated.Field(index).IsZero() && read.Field(index).IsZero() {
			return stated.Type().Field(index).Name
		}
	}
	return ""
}

func (op Operation[I, O]) answers() (AnswerSet, error) {
	answers := AnswerSet{AnswerForm: op.Answers}
	output := reflect.TypeFor[O]()
	typ, err := answerType(output)
	if err != nil {
		return answers, err
	}
	if answers.Headers, err = outputHeaders(output, op.Answers.Headers); err != nil {
		return answers, err
	}
	if len(op.Answers.PassedOn) > 0 && (typ != nil || len(answers.Headers) > 0) {
		return answers, errors.New("its Answers pass on the statuses of another server, and its output has a Body or a header, of which the document would say nothing: give the output neither")
	}
	if typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ != nil {
		answers.Response = reflect.Zero(typ).Interface()
	}
	_, answersBody := output.FieldByName("Body")
	answers.Status = cmp.Or(op.Huma.DefaultStatus, map[bool]int{true: http.StatusOK, false: http.StatusNoContent}[answersBody])
	return answers, nil
}

// outputHeaders is stated with each header that a field of output sends, described by its doc tag. Huma
// sends each field but Status, Body and an embedded one, under the field's own name where it has no header
// tag. The document states an ETag nowhere (AnswerSet.NoETag), and a hidden field asks to stay out of it.
func outputHeaders(output reflect.Type, stated map[string]string) (map[string]string, error) {
	headers := maps.Clone(stated)
	for _, field := range reflect.VisibleFields(output) {
		name := cmp.Or(field.Tag.Get("header"), field.Name)
		if field.Anonymous || !field.IsExported() || name == "Status" || name == "Body" || name == "ETag" || field.Tag.Get("hidden") == "true" || headers[name] != "" {
			continue
		}
		description := field.Tag.Get("doc")
		if description == "" {
			return nil, fmt.Errorf("its output sends the header %s, of which the document would say nothing: describe it in the field's doc tag", name)
		}
		if headers == nil {
			headers = map[string]string{}
		}
		headers[name] = description
	}
	return headers, nil
}

func (op Operation[I, O]) input() inputShape {
	if op.shape != nil {
		return *op.shape
	}
	shape, err := shapeOf(reflect.TypeFor[I](), op.Policy.Undecoded || op.Policy.TestHook)
	if err == nil {
		err = shape.fits(op.Huma.Path)
	}
	if err != nil {
		op.refuse(err)
	}
	return shape
}

func (op Operation[I, O]) refuse(err error) {
	panic(fmt.Sprintf("module %s: %s %s: %v", op.module, op.Huma.Method, op.Huma.Path, err))
}

// Input is op's input as the server's decoder read it into request, for a handler that takes the
// request itself.
func (op Operation[I, O]) Input(request *Request) *I {
	input := new(I)
	_ = op.input().fill(reflect.ValueOf(input).Elem(), request)
	return input
}

// At is the operation as it is served at version, with its registration as Huma's operation and its
// Reader, and false where it is not served there.
func (facts OperationFacts) At(version int) (OperationFacts, bool) {
	registered, served := facts.Registration(version)
	if !served {
		return facts, false
	}
	facts.Huma = registered
	switch {
	case version == 2 && facts.HumaReadsV2:
		facts.Reader = ReadByHuma
	case facts.readByModule():
		facts.Reader = ReadByModule
	case facts.ServedBefore:
		facts.Reader = ReadByDecoder
	default:
		facts.Reader = ReadByHuma
	}
	return facts, true
}

// Decoded reports whether the server's decoder reads the operation's request at the version that At
// placed it at.
func (facts OperationFacts) Decoded() bool { return facts.Reader == ReadByDecoder }

func (facts OperationFacts) readByModule() bool {
	return facts.Policy.Undecoded || facts.Policy.TestHook
}

func (facts OperationFacts) needsReader() bool {
	return facts.Policy.Undecoded || facts.Policy.TestHook && (facts.Query != nil || facts.Body.Kind != BodyNone)
}

// TestHookV2Pattern is the pattern at which /api/v2 serves the test hook that /api/v1 serves at
// pattern.
func TestHookV2Pattern(pattern string) string {
	rest := strings.TrimPrefix(pattern, "/api/v1")
	rest = strings.Replace(rest, "/_test", "", 1)
	return "/api/v2/_test" + rest
}

func servedPath(policy Policy, path string, version int) string {
	if policy.TestHook && version == 2 {
		return TestHookV2Pattern("/api/v1" + path)
	}
	if policy.Versions == OnlyInternal {
		return InternalRoot + path
	}
	return "/api/v" + strconv.Itoa(version) + path
}

// Registration is the Huma operation to register at version's path, with the operation ID that the
// document gives that path and its own tags and body, and false where the operation is not served at
// that version. /api/v2 serves every test hook under one /api/v2/_test, at the hook's own path without
// its _test segment. An operation of Dispatch's own programs (OnlyInternal) has one address, under
// InternalRoot, and is in everything else an operation of version 2.
func (facts OperationFacts) Registration(version int) (huma.Operation, bool) {
	if version == 1 && (facts.Policy.Versions == OnlyV2 || facts.Policy.Versions == OnlyInternal) {
		return huma.Operation{}, false
	}
	registered := facts.Huma
	registered.Path = servedPath(facts.Policy, facts.Huma.Path, version)
	registered.OperationID = OperationID(registered.Method, registered.Path)
	registered.Tags = slices.Clone(registered.Tags)
	if facts.Huma.RequestBody != nil {
		body := *facts.Huma.RequestBody
		body.Content = maps.Clone(body.Content)
		registered.RequestBody = &body
	}
	return registered, true
}

// Set is one module's operations. It seals on its first read, so the composition reads every
// operation the module declares, and a declaration after it panics.
type Set struct {
	module   string
	defaults Policy

	mu         sync.Mutex
	sealed     bool
	operations []OperationFacts
}

// NewSet is the empty set of module, whose defaults fill what each declared policy leaves out.
func NewSet(module string, defaults Policy) *Set {
	return &Set{module: module, defaults: defaults}
}

var undeclaredQueryKey = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}

// Declare stores op in set with the set's defaults filling what its policy leaves out, and
// returns the stored operation. It panics where no reader could read op's input or the document could
// not state its types.
func Declare[I, O any](set *Set, op Operation[I, O]) Operation[I, O] {
	op.Policy = op.Policy.WithDefaults(set.defaults)
	if op.Policy.Versions != 0 && !op.Policy.Undecoded && !op.Policy.TestHook {
		op.Policy.Refusals = slices.Concat([]apicode.Refusal{undeclaredQueryKey}, op.Policy.Refusals)
	}
	op.module, op.defaults = set.module, set.defaults
	shape := op.input()
	op.shape = &shape
	set.mu.Lock()
	defer set.mu.Unlock()
	if set.sealed {
		panic(fmt.Sprintf("module %s declares %s %s after its set was first read", set.module, op.Huma.Method, op.Huma.Path))
	}
	set.operations = append(set.operations, op.Facts())
	return op
}

// Operations seals set and returns its operations in declaration order.
func (set *Set) Operations() []OperationFacts {
	set.mu.Lock()
	defer set.mu.Unlock()
	set.sealed = true
	return slices.Clone(set.operations)
}
