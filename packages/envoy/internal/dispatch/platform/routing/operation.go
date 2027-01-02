package routing

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
)

// Operation is one route of a module in Huma's form: the Huma operation, with its unversioned
// path, its input and output types, and the facts that a route row holds beside it, which the policy
// layer, the decoder and both documents read. A declared operation is not changed again: each
// registration takes its own copy (Registration), since huma.Register writes into the operation it is
// given.
//
// I is an ordinary input of Huma's: a field with a path, query or header tag is a parameter, and Body
// the JSON body, which the request can leave out where it is a pointer. A field of type UploadFile is
// the file of an upload. An embedded struct gives its fields, and an embedded Chain what the policy
// layer knows of the request. A query key given with no value is refused where Huma reads, unless its
// tag says allowEmptyValue:"true". Where the server's decoder reads, a key of free text takes an
// empty value, unless its tag says "false", and any other key refuses one. A Resolve sees a key's
// default where the query said 0 or false and the request has a body; the handler sees what the query
// said. Who reads the request decides which rules of the tags are checked (Reader).
//
// O is an ordinary output of Huma's: a field with a header tag, Status and Body. Huma.DefaultStatus is
// the status of its success: where it is 0, 200 with a Body and 204 without. An output whose Status is 0
// answers it.
//
// Policy is the declared policy; Declare fills what it leaves out from its module's defaults. Body and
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

// BodyForm is what the input's type does not state of the body (RequestBody): the arms of a union
// with the kind of their choice and whether the request can leave it out, where the input's Body is
// an any; and, of each body, that the handler checks its text, that no log may hold it, and that an
// upload's bytes go into a document.
//
// TextChecked changes nothing where Huma reads the request: a body with text that Dispatch cannot
// store is refused there (ReadJSON). At an address that the server's decoder reads, a Sensitive body
// is left unread and the input's Body empty, so only a handler that takes the request can read it
// (BindHandler).
type BodyForm struct {
	Kind          BodyKind
	Arms          map[string]reflect.Type
	Optional      bool
	TextChecked   bool
	Sensitive     bool
	WritesContent bool
}

// AnswerForm is what the output's type does not state of the answers (AnswerSet).
type AnswerForm struct {
	Headers            map[string]string
	Nullable           bool
	Advice             any
	OtherAdvice        []any
	Also, Refusals     []StatusBody
	Opaque             string
	OpaqueContentTypes []string
	NoETag, TaggedAtV1 string
}

// Generated marks op as an operation whose handler code is generated; only it sets the mark.
func Generated[I, O any](op Operation[I, O]) Operation[I, O] {
	op.generated = true
	return op
}

// OperationRef names one operation: a module declares at most one operation for a method and an
// unversioned path.
type OperationRef struct {
	Method, Path string
}

// Ref is the operation's name within its module.
func (op Operation[I, O]) Ref() OperationRef {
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
// (Binding.AtServedAddress), and Reader is who reads the request at the version that At placed the
// operation at. Register registers the operation
// of facts on an API that serves nothing, for the document: its handler answers nothing.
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
	Reader       Reader

	Register func(api huma.API, facts OperationFacts)
}

// Reader is who reads the parameters and the body of an operation's requests at one version.
type Reader int

const (
	// ReadByHuma is an address that was not served before the operation: Huma reads and checks the input.
	ReadByHuma Reader = iota + 1
	// ReadByDecoder is an address that was: the server's decoder reads it, and answers as it did. It
	// holds a query key to its enum, closedset, minimum and maximum, and a body to its Go types and
	// its own check (JSONBodyValidator). It passes over each other rule of a tag, such as required,
	// maxLength, pattern or the enum of a body's member. No check at the start refuses such a tag, so
	// the handler holds the request to it.
	ReadByDecoder
	// ReadByModule is a request that the binding's input reader reads (WithInputReader), when the
	// handler asks for it (Chain.ReadInput). The input's query keys and its Body stay empty: they
	// state the request for the document and for Call.
	ReadByModule
)

func (op Operation[I, O]) Facts() OperationFacts {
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
	if err != nil {
		op.refuse(err)
	}
	facts.Huma.DefaultStatus = facts.Answers.Status
	return facts
}

func (op Operation[I, O]) answers() (AnswerSet, error) {
	form := op.Answers
	answers := AnswerSet{
		Headers: form.Headers, Nullable: form.Nullable, Advice: form.Advice, OtherAdvice: form.OtherAdvice, Also: form.Also, Refusals: form.Refusals,
		Opaque: form.Opaque, OpaqueContentTypes: form.OpaqueContentTypes, NoETag: form.NoETag, TaggedAtV1: form.TaggedAtV1,
	}
	typ, err := answerType(reflect.TypeFor[O]())
	if err != nil {
		return answers, err
	}
	if typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ != nil {
		answers.Response = reflect.Zero(typ).Interface()
	}
	_, answersBody := reflect.TypeFor[O]().FieldByName("Body")
	answers.Status = cmp.Or(op.Huma.DefaultStatus, map[bool]int{true: http.StatusOK, false: http.StatusNoContent}[answersBody])
	return answers, nil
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
	return "/api/v" + strconv.Itoa(version) + path
}

// Registration is the Huma operation to register at version's path, with the operation ID that the
// document gives that path and its own copy of each map and slice, and false where the operation is
// not served at that version. /api/v2 serves every test hook under one /api/v2/_test, at the hook's
// own path without its _test segment.
func (facts OperationFacts) Registration(version int) (huma.Operation, bool) {
	if facts.Policy.Versions == OnlyInternal || version == 1 && facts.Policy.Versions == OnlyV2 {
		return huma.Operation{}, false
	}
	registered := facts.Huma
	registered.Path = servedPath(facts.Policy, facts.Huma.Path, version)
	registered.OperationID = OperationID(registered.Method, registered.Path)
	registered.Errors = slices.Clone(registered.Errors)
	registered.Middlewares = slices.Clone(registered.Middlewares)
	registered.Tags = slices.Clone(registered.Tags)
	registered.Metadata = maps.Clone(registered.Metadata)
	registered.Extensions = maps.Clone(registered.Extensions)
	registered.Callbacks = maps.Clone(registered.Callbacks)
	registered.Servers = slices.Clone(registered.Servers)
	registered.Security = slices.Clone(registered.Security)
	registered.Parameters = make([]*huma.Param, 0, len(facts.Huma.Parameters))
	for _, param := range facts.Huma.Parameters {
		copied := *param
		registered.Parameters = append(registered.Parameters, &copied)
	}
	if facts.Huma.RequestBody != nil {
		body := *facts.Huma.RequestBody
		body.Content = maps.Clone(body.Content)
		registered.RequestBody = &body
	}
	if facts.Huma.Responses != nil {
		registered.Responses = make(map[string]*huma.Response, len(facts.Huma.Responses))
		for status, response := range facts.Huma.Responses {
			copied := *response
			copied.Content = maps.Clone(copied.Content)
			copied.Headers = maps.Clone(copied.Headers)
			registered.Responses[status] = &copied
		}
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

// NewSet is the empty set of module, whose defaults fill what each declared policy leaves out. The
// server does not start where they set a field that only an operation states, such as Caller, Sight,
// Read or Scope (requestkit.DefaultRefusals).
func NewSet(module string, defaults Policy) *Set {
	return &Set{module: module, defaults: defaults}
}

// Declare stores op in set with the set's defaults filling what its policy leaves out, and
// returns the stored operation. It panics where no reader could read op's input or the document could
// not state its types.
func Declare[I, O any](set *Set, op Operation[I, O]) Operation[I, O] {
	op.Policy = op.Policy.WithDefaults(set.defaults)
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
