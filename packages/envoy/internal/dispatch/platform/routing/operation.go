package routing

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
)

// Operation is one route of a module in Huma's form: the Huma operation, with its unversioned
// path, and the facts that today's route row holds beside it, which the policy layer, the decoder
// and both documents read. A declared operation is not changed again: each registration takes its
// own copy (Registration), since huma.Register writes into the operation it is given.
type Operation[I, O any] struct {
	Huma huma.Operation
	// Policy is the declared policy; Declare fills what it leaves out from its module's defaults.
	Policy Policy
	// Query is a zero value of the operation's query type, as a row's Query is.
	Query   any
	Body    RequestBody
	Answers AnswerSet

	// DecisionBlockExempt is why the operation leaves an ask block in its body unrefused, and
	// GoingExempt why the going catalogue leaves its write out: each a reason, as a row states it,
	// and empty for an operation that is not exempt.
	DecisionBlockExempt string
	GoingExempt         string

	module    string
	defaults  Policy
	generated bool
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

func (op Operation[I, O]) Ref() OperationRef {
	return OperationRef{Method: op.Huma.Method, Path: op.Huma.Path}
}

// OperationFacts is an operation without its Go types as type parameters, for the code that reads
// every operation of a set alike.
type OperationFacts struct {
	Ref    OperationRef
	Module string
	Huma   huma.Operation
	Policy Policy
	// Defaults are its module's defaults, which Policy already holds where the operation states
	// none of its own; zero for an operation no set stores.
	Defaults Policy
	Query    any
	Body     RequestBody
	Answers  AnswerSet
	Input    reflect.Type
	Output   reflect.Type

	Generated           bool
	DecisionBlockExempt string
	GoingExempt         string

	// Register registers the operation, as registered states it, on an API that serves nothing, for
	// the document: its handler answers nothing.
	Register func(api huma.API, registered huma.Operation)
}

func (op Operation[I, O]) Facts() OperationFacts {
	return OperationFacts{
		Ref: op.Ref(), Module: op.module, Huma: op.Huma, Policy: op.Policy, Defaults: op.defaults, Query: op.Query, Body: op.Body,
		Answers: op.Answers, Input: reflect.TypeFor[I](), Output: reflect.TypeFor[O](), Generated: op.generated,
		DecisionBlockExempt: op.DecisionBlockExempt, GoingExempt: op.GoingExempt,
		Register: func(api huma.API, registered huma.Operation) {
			huma.Register(api, registered, func(context.Context, *I) (*O, error) { return nil, nil })
		},
	}
}

// Decoded reports whether the server's decoder reads the operation's request; where it does not
// (Policy.Undecoded, Policy.TestHook), a typed binding reads it with its module's input reader.
func (facts OperationFacts) Decoded() bool {
	return !facts.Policy.Undecoded && !facts.Policy.TestHook
}

// needsReader reports whether a typed binding of the operation needs an input reader: a test hook
// that declares no query and no body has nothing to read.
func (facts OperationFacts) needsReader() bool {
	return facts.Policy.Undecoded || facts.Policy.TestHook && (facts.Query != nil || facts.Body.Kind != BodyNone)
}

// servedPath is the path that version serves an operation of policy at, from its unversioned path.
func servedPath(policy Policy, path string, version int) string {
	if policy.TestHook && version == 2 {
		return TestHookV2Path("/api/v1" + path)
	}
	return "/api/v" + strconv.Itoa(version) + path
}

// TestHookV2Path is where /api/v2 serves the test hook of the /api/v1 path v1: every hook under
// one /api/v2/_test, at its own path without its _test segment.
func TestHookV2Path(v1 string) string {
	return "/api/v2/_test" + strings.Replace(strings.TrimPrefix(v1, "/api/v1"), "/_test", "", 1)
}

// Registration is the Huma operation to register at version's path, with today's operation ID for
// that path and its own copy of each map and slice, and false where the operation is not served
// at that version.
func (facts OperationFacts) Registration(version int) (huma.Operation, bool) {
	if version == 1 && facts.Policy.Versions == OnlyV2 {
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

func NewSet(module string, defaults Policy) *Set {
	return &Set{module: module, defaults: defaults}
}

func (set *Set) Module() string { return set.module }

// Declare stores op in set with the set's defaults filling what its policy leaves out, and
// returns the stored operation.
func Declare[I, O any](set *Set, op Operation[I, O]) Operation[I, O] {
	op.Policy = op.Policy.WithDefaults(set.defaults)
	op.module, op.defaults = set.module, set.defaults
	set.mu.Lock()
	defer set.mu.Unlock()
	if set.sealed {
		panic(fmt.Sprintf("module %s declares %s %s after its set was first read", set.module, op.Huma.Method, op.Huma.Path))
	}
	set.operations = append(set.operations, op.Facts())
	declaring.Lock()
	Declared = append(Declared, op.Facts())
	declaring.Unlock()
	return op
}

// Operations seals set and returns its operations in declaration order.
func (set *Set) Operations() []OperationFacts {
	set.mu.Lock()
	defer set.mu.Unlock()
	set.sealed = true
	return slices.Clone(set.operations)
}

// Declared is every operation that the process has declared. It is in no commit that lands.
var (
	declaring sync.Mutex
	Declared  []OperationFacts
)
