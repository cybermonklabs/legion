package routing

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

// Request is what the chain read of one request before the operation's handler, from which the
// binding fills a typed handler's input: the path values, the headers, the body's bytes (Raw), the API
// version and the caller resolver, and the decoder's read at an address that the decoder reads
// (Query, Values, Body, Members, File). Huma hands a typed handler a context alone, so the chain puts
// the value there (WithRequest); a handler outside package api that takes the request itself reads it
// from the request's context (RequestOf).
//
// PathValue is the request's own PathValue. ReadInput is the input reader a module declares for a
// request the decoder does not read. ErrorWriter answers an error as the server's error writer
// does, for WriteError. Page is the page that the decoder opened for a list that declares its orders
// (Policy.Orders), and OpenPage opens it where Huma read the query, for Chain.Page. Problem is the server's refusal for an error that a typed handler returned,
// for ProblemFor; its error line names operation as its site. Refused is told the refusal that a
// typed handler or its body's own check returned ready-made, which Huma writes itself, so that the
// server keeps the same record of it as of one that its own writers write. DropAnswer lets go of the
// request's Idempotency-Key, with no answer kept under it, where the request was refused before its
// handler began (MarkRefused). LeaveOut takes members out of an answer at a past time, for the function
// LeaveOut. DryRun says that the chain admitted the request as a dry run (Policy.DryRunKey): a handler
// takes it from here alone, since a request that only its own input calls a dry run was admitted as the
// write, and its answer is kept as the write's.
type Request struct {
	Query       any
	Values      map[string][]string
	Body        any
	Members     map[string]json.RawMessage
	Raw         []byte
	Page        *keyset.Page
	OpenPage    func(own func(url.Values) bool, order keyset.Order, limit int) (*keyset.Page, error)
	File        *UploadFile
	MediaType   string
	PathValue   func(name string) string
	Headers     http.Header
	Version     int
	Callers     Callers
	ReadInput   func() (any, error)
	ErrorWriter func(w http.ResponseWriter, r *http.Request, err error)
	Problem     func(ctx context.Context, operation string, err error) *Problem
	Refused     func(refusal *Problem)
	DropAnswer  func()
	LeaveOut    func(members ...string)
	DryRun      bool

	writer            http.ResponseWriter
	address           *url.URL
	handling, refused bool
}

// MarkRefused notes that the request was refused before its handler. Huma asks the error constructor for the refusal of
// a typed handler's error too, and that one is the handler's own answer: once the handler has begun,
// MarkRefused does nothing.
func (request *Request) MarkRefused() { request.refused = request.refused || !request.handling }

// Writer is the writer that the chain gave the operation's handler, and nil for a value that
// Compose did not put on its request. Huma asks for the refusal of a typed handler's error with the
// request's context alone, and the mark that the request's client closed it is on the writer.
func (request *Request) Writer() http.ResponseWriter { return request.writer }

type requestKey struct{}

// WithRequest is ctx with request as the request value that RequestOf reads.
func WithRequest(ctx context.Context, request *Request) context.Context {
	return context.WithValue(ctx, requestKey{}, request)
}

// RequestOf is the request value of ctx, and false where the chain put none there.
func RequestOf(ctx context.Context) (*Request, bool) {
	request, ok := ctx.Value(requestKey{}).(*Request)
	return request, ok
}

// LeaveOut names members of the answer, as JSON Pointers, that the records at a past time cannot
// give: the answer omits each and lists it in Dispatch-As-Of-Absent. The operation's policy declares
// them (Policy.AbsentFields), and a handler calls it before it writes its status. An answer of the
// present gives every member.
func LeaveOut(ctx context.Context, members ...string) {
	if request, ok := RequestOf(ctx); ok && request.LeaveOut != nil {
		request.LeaveOut(members...)
	}
}

// Callers resolves the request's caller in each form a handler asks for. Each value is whatever
// the server's resolver gives (a handler asserts model.Actor, auth.Principal or model.Viewer), since
// this package names no type of theirs.
//
// Optional is the caller, where the request names one, and whether it is a person at a browser. From is
// the caller checked against an actor the body supplies. Person is the acting person, after its scope
// check. Admitted is the caller the route's gate admitted, and whether it is a person at a browser.
// Principal is the verified principal that a browser's sign-in names for person: served is false where
// the deployment's sign-in names none. Viewer is what the admitted caller sees on ctx, the request's
// context or one made from it: the viewer the sight gate read, where it read one.
type Callers struct {
	Optional  func() (actor any, human bool, err error)
	From      func(supplied any) (any, error)
	Person    func() (any, error)
	Admitted  func() (actor any, human bool, err error)
	Principal func(person string) (principal any, verified, served bool, err error)
	Viewer    func(ctx context.Context) (any, error)
}

// NewCallers resolves the optional caller and the acting person each at most once, when a
// handler first asks, so each refusal comes at the point in the handler that asks.
func NewCallers(optional func() (any, bool, error), from func(supplied any) (any, error), person func() (any, error)) Callers {
	callers := Callers{From: from}
	if optional != nil {
		var once sync.Once
		var caller any
		var human bool
		var err error
		callers.Optional = func() (any, bool, error) {
			once.Do(func() { caller, human, err = optional() })
			return caller, human, err
		}
	}
	if person != nil {
		callers.Person = sync.OnceValues(person)
	}
	return callers
}

// Hooks are what a module gives the chain's checks. Project, DocumentOwner and ID are lookups: the
// layer keeps every decision and every refusal, so no hook gets a writer.
//
// Project is the project the request's path addresses and whether it is private; "" with a nil
// error means the path addresses nothing. DocumentOwner is the project of the document the path
// names, for the hidden-document check. ID resolves the path's hole (id or block_id) from its
// prefix, among the rows that viewer, a value of Callers.Viewer, sees: "" means that none of them starts
// with it, and a row that the viewer does not see counts as none, or its prefix would tell the caller
// that it exists. A prefix that two of them start with is an error.
//
// A lookup gets the path's values and no request, since the chain also judges a write that nobody has
// sent: whether a caller may write what it reads.
//
// AuthorizeBeforeRun, AuthorizeRequestKey and AuthorizeStoredSuccess hold a keyed write to what its caller may do
// now, before the server answers it from what it stored under the key. The first runs before the check of the
// command bar's run that the write names, and not at all where it names none. The second runs before the key is
// looked up. The third gets the body of the stored success, before it is answered again, and answers what this
// caller gets: that body, or a cut of it. An error of any refuses the request, and a nil hook checks nothing,
// but for a Recovery under ReplaysEach: there a stored success with no recovery point is answered again only by
// AuthorizeStoredSuccess, and is refused where that is nil.
//
// KeepsDecision says whether the module keeps, under the key of owner, a decision about the write that the server
// did not store. A write whose run is over, or is another person's, is answered from that decision.
//
// BeforeClaim gives that decision, before the server stores the key for the write and wherever the server holds
// no answer of its own. Where kept is false the write goes on. Where it is true the handler does not run, and the
// caller gets the answer, or the refusal that err is, marked as a replay. An err with no kept decision refuses the
// request. digest is the server's digest of the request, and "" where the server read no body.
//
// Recovery answers the repeat of a write that was committed and whose answer was lost. A binding without
// one has such a repeat refused, since the server knows only that the write stands.
//
// WithholdsStoredSuccess gets the stored body before AuthorizeStoredSuccess does, and says whether it names something
// that the caller cannot read now. Where it does, the server answers that the write stands and gives no part of that body, and the
// write does not run again. An error refuses the request: one of package api or of the store, since any other, a ready
// *Problem too, is answered as a 500. The server keeps no 4xx answer of an operation with this hook under the key,
// since a refusal can name the same thing, so a repeat of a refused write runs again.
//
// Reread answers a repeat of a kept success with what was written as it is now. It is for a write whose success has an
// id and a body at its top; any other kept success goes back as it was kept. id, status and stored are of the kept
// success, as AuthorizeStoredSuccess leaves it, and answer is a value for the body of this one, a JSON object. The
// server writes it with that status and adds each member of wirekit.ReplayKeptMembers that stored has and answer
// lacks. So a hook that leaves such a member out gets the kept one back, unless AuthorizeStoredSuccess cut it. The
// server also reads the write_recipients of the kept write again. An error refuses the repeat. The server reads the
// caller's projects again before it asks Reread, since the caller can have lost one after the gates in front, and
// request.Callers.Viewer(ctx) is that viewer. Reread stands beside neither WithholdsStoredSuccess nor a Recovery,
// since the server would not ask both.
//
// KeyedFor selects the rule for a repeat by what one request asks. It runs for each request, with a key or
// without, after AuthorizeRequestKey and before the key is looked up. Where selected is false, or the rule is not
// Unkeyed, the other hooks are the rule. The hook finds the body in request.Body and its members in request.Members,
// whether the server's decoder reads the address (ReadByDecoder) or Huma does (ReadByHuma). A sensitive body is not
// there: where Huma reads it, the hook has request.Raw alone, for ReadJSON, and a body that it cannot read selects
// nothing, since Huma refuses the request next.
//
// The server asks the hooks of a keyed write in this order: AuthorizeBeforeRun, KeepsDecision, AuthorizeRequestKey,
// KeyedFor, BeforeClaim, and for the repeat of a stored success WithholdsStoredSuccess, AuthorizeStoredSuccess and Reread. A
// hook that answers the request is the last one asked. A request that takes no key is not answered from a decision:
// BeforeClaim is not asked, and one whose run is over, or is another person's, is refused.
type Hooks struct {
	Project                func(ctx context.Context, path PathValues) (project string, private bool, err error)
	DocumentOwner          func(ctx context.Context, path PathValues) (project string, private bool, err error)
	ID                     func(ctx context.Context, viewer any, path PathValues, hole, prefix string) (id string, err error)
	AuthorizeBeforeRun     func(ctx context.Context, request *Request) error
	AuthorizeRequestKey    func(ctx context.Context, request *Request) error
	AuthorizeStoredSuccess func(ctx context.Context, request *Request, stored []byte) (answer []byte, err error)
	BeforeClaim            func(ctx context.Context, request *Request, owner, key, digest string) (answer Recovered, kept bool, err error)
	KeepsDecision          func(ctx context.Context, request *Request, owner, key string) (kept bool, err error)
	KeyedFor               func(ctx context.Context, request *Request) (rule KeyedRule, selected bool)
	Recovery               *Recovery
	Reread                 func(ctx context.Context, request *Request, id string, status int, stored []byte) (answer any, err error)
	WithholdsStoredSuccess func(ctx context.Context, request *Request, stored []byte) (withheld bool, err error)
}

// KeyedRule is the rule for a repeat that KeyedFor selects for one request, in the place of the binding's own hooks.
//
// Unkeyed is a request that takes no Idempotency-Key: one that it brings is not looked up and keeps nothing, so the
// write runs each time it is sent. That holds for a step of an invocation too, unless KeyedInInvocation is set: such
// a step takes its key, and the binding's own hooks are its rule.
type KeyedRule struct {
	Unkeyed           bool
	KeyedInInvocation bool
}

// PathValues is the values of a route pattern's wildcards, as an *http.Request holds them.
type PathValues interface {
	PathValue(name string) string
}

// HookNeeds says which of a binding's hooks an operation's policy reads, as api's chain decides.
type HookNeeds struct {
	Project, DocumentOwner, ID bool
}

// Binding is one operation with its handler and its module's hooks, ready for the composition to
// register on a Huma API at each version it serves.
type Binding struct {
	facts    OperationFacts
	shape    inputShape
	output   reflect.Type
	hooks    Hooks
	typed    bool
	handled  bool
	register func(api huma.API, facts OperationFacts)
	handler  http.HandlerFunc
	reader   func(*http.Request) (any, error)
}

// WithInputReader gives an operation that its module reads (ReadByModule) the module's read of the
// request, which Chain.ReadInput calls.
func (binding Binding) WithInputReader(read func(*http.Request) (any, error)) Binding {
	binding.reader = read
	return binding
}

// AtServedAddress is binding at an address that the server served before the operation took it over
// (OperationFacts.ServedBefore). The composition says so of it, and its module does not know.
func (binding Binding) AtServedAddress() Binding {
	binding.facts.ServedBefore = true
	return binding
}

// HumaReadsV2 is binding at a served address, whose /api/v2 requests Huma reads from now on, with the
// codes of a new address, while the decoder goes on reading those of /api/v1. So an operation of both
// versions need not wait for the end of /api/v1.
func (binding Binding) HumaReadsV2() Binding {
	binding.facts.ServedBefore, binding.facts.HumaReadsV2 = true, true
	return binding
}

// Bind binds a typed operation to its handler, which reads only its input and returns its output or an
// error. The handler does not see who read the input (OperationFacts.Reader).
func Bind[I, O any](op Operation[I, O], h func(context.Context, *I) (*O, error), hooks Hooks) Binding {
	facts, shape := op.Facts(), op.input()
	handle := func(ctx context.Context, input *I, fill func(reflect.Value, *Request) error) (*O, error) {
		request, ok := RequestOf(ctx)
		if !ok {
			return nil, fmt.Errorf("%s %s: the request reached its handler with no request value", facts.Ref.Method, facts.Ref.Path)
		}
		var output *O
		err := fill(reflect.ValueOf(input).Elem(), request)
		if err != nil {
			request.MarkRefused()
		} else {
			request.handling = true
			output, err = h(ctx, input)
		}
		err = coded(err)
		if refusal, refused := errors.AsType[*Problem](err); refused && request.Refused != nil {
			request.Refused(refusal)
		}
		if output != nil {
			if status := reflect.ValueOf(output).Elem().FieldByName("Status"); status.IsValid() && status.Kind() == reflect.Int && status.IsZero() {
				status.SetInt(int64(facts.Answers.Status))
			}
		}
		return output, err
	}
	return Binding{facts: facts, shape: shape, output: reflect.TypeFor[O](), hooks: hooks, typed: true, handled: h != nil, register: func(api huma.API, facts OperationFacts) {
		register(api, facts, shape, func(ctx context.Context, input *I) (*O, error) {
			return handle(ctx, input, func(value reflect.Value, request *Request) error {
				if err := shape.complete(value, request); err != nil {
					return err
				}
				return shape.openPage(facts.Policy, value, request)
			})
		}, func(ctx context.Context) (*O, error) {
			return handle(ctx, new(I), shape.fill)
		})
	}}
}

// BindHandler binds a generated operation to a handler that takes the request and the writer the
// chain gives it, and reads its input with Operation.Input; Huma's own read and write steps never run.
func BindHandler[I, O any](op Operation[I, O], h http.HandlerFunc, hooks Hooks) Binding {
	facts, shape := op.Facts(), op.input()
	return Binding{facts: facts, shape: shape, output: reflect.TypeFor[O](), hooks: hooks, handled: h != nil, handler: h, register: func(api huma.API, facts OperationFacts) {
		register[I, O](api, facts, shape, nil, func(context.Context) (*O, error) {
			return nil, fmt.Errorf("%s %s: Huma reached the handler step of a generated operation", facts.Ref.Method, facts.Ref.Path)
		})
	}}
}

// register registers the operation of facts on api: with its input where Huma reads that, and with none
// where the chain has read the request, so that Huma reads nothing of it.
func register[I, O any](api huma.API, facts OperationFacts, shape inputShape, read func(context.Context, *I) (*O, error), given func(context.Context) (*O, error)) {
	if facts.Reader != ReadByHuma {
		huma.Register(api, facts.Huma, func(ctx context.Context, _ *struct{}) (*O, error) { return given(ctx) })
		return
	}
	huma.Register(api, facts.Huma, read)
	shape.finishParameters(RegisteredOperation(api, facts.Huma))
}

// RegisteredOperation is the operation that Huma registered on api for registered.
func RegisteredOperation(api huma.API, registered huma.Operation) *huma.Operation {
	item := api.OpenAPI().Paths[registered.Path]
	return map[string]*huma.Operation{
		http.MethodGet: item.Get, http.MethodPut: item.Put, http.MethodPost: item.Post, http.MethodDelete: item.Delete, http.MethodPatch: item.Patch,
	}[registered.Method]
}

// Facts are the facts of the operation that is bound.
func (binding Binding) Facts() OperationFacts { return binding.facts }

// Hooks are what the binding's module gives the chain.
func (binding Binding) Hooks() Hooks { return binding.hooks }

// Handled reports whether the binding was given a handler, for the composition's refusal of one
// that was not.
func (binding Binding) Handled() bool { return binding.handled }

// Layer is what the composition gives the policy layer: the chain that the server builds for an
// operation; its read of a request into the request value; and which hooks a policy reads. Chain gets
// the operation as it is registered at the version served, since the server reads the version and the
// pattern from its path. TestHooks is the server's test-hooks flag, without which Compose serves
// no test hook.
type Layer struct {
	Chain     func(OperationFacts) func(http.Handler) http.Handler
	Request   func(*http.Request) *Request
	Needs     func(OperationFacts) HookNeeds
	TestHooks bool
}

// Compose registers each binding on api behind the policy layer, at each version of the API that
// serves its operation. Before it serves anything, it refuses a binding whose form does not match its
// operation, one that lacks a lookup its policy reads, so no nil lookup is reached at request time, one
// whose input its reader at a version cannot read, and one whose Recovery cannot answer a repeat of its
// operation.
//
// Huma answers a typed operation as one that accepts application/json, since the server answers JSON
// whatever the client accepts; the handler reads the headers that the client sent. Two operations of
// one served path are the mux's to refuse.
func Compose(api huma.API, layer Layer, bindings []Binding) error {
	for _, binding := range bindings {
		facts := binding.facts
		switch {
		case binding.typed && facts.Generated:
			return fmt.Errorf("%s %s of module %s is generated and bound to a typed handler: bind it with BindHandler",
				facts.Ref.Method, facts.Ref.Path, facts.Module)
		case !binding.typed && !facts.Generated:
			return fmt.Errorf("%s %s of module %s is bound with BindHandler and was not made with Generated: bind it with Bind",
				facts.Ref.Method, facts.Ref.Path, facts.Module)
		}
		switch {
		case binding.typed && facts.needsReader() && binding.reader == nil:
			return fmt.Errorf("%s %s of module %s: the decoder does not read its request, and its binding gives no input reader (WithInputReader)",
				facts.Ref.Method, facts.Ref.Path, facts.Module)
		case !facts.readByModule() && binding.reader != nil:
			return fmt.Errorf("%s %s of module %s: the server reads its request, and its binding gives an input reader too",
				facts.Ref.Method, facts.Ref.Path, facts.Module)
		}
		for _, version := range []int{1, 2} {
			at, served := facts.At(version)
			if !served {
				continue
			}
			if err := binding.shape.readBy(at); err != nil {
				return fmt.Errorf("%s %s of module %s at %s: %w", facts.Ref.Method, facts.Ref.Path, facts.Module, at.Huma.Path, err)
			}
		}
		if recovery := binding.hooks.Recovery; recovery != nil {
			if err := recovery.fits(binding); err != nil {
				return fmt.Errorf("%s %s of module %s: %w", facts.Ref.Method, facts.Ref.Path, facts.Module, err)
			}
		}
		needs := layer.Needs(facts)
		for _, hook := range []struct {
			name   string
			needed bool
			given  bool
		}{
			{"Project", needs.Project, binding.hooks.Project != nil},
			{"DocumentOwner", needs.DocumentOwner, binding.hooks.DocumentOwner != nil},
			{"ID", needs.ID, binding.hooks.ID != nil},
		} {
			if hook.needed && !hook.given {
				return fmt.Errorf("%s %s of module %s: its policy reads the %s hook, and its binding gives none",
					facts.Ref.Method, facts.Ref.Path, facts.Module, hook.name)
			}
		}
	}
	for _, binding := range bindings {
		if binding.facts.Policy.TestHook && !layer.TestHooks {
			continue
		}
		for _, version := range []int{1, 2} {
			if facts, served := binding.facts.At(version); served {
				binding.serve(api, layer, facts)
			}
		}
	}
	listClosedSets(api.OpenAPI().Components.Schemas)
	return nil
}

func (binding Binding) serve(api huma.API, layer Layer, facts OperationFacts) {
	registered := facts
	registered.Huma.RequestBody = nil
	if facts.Reader == ReadByHuma {
		registered.Huma.MaxBodyBytes = -1
		registered.Huma.RejectUnknownQueryParameters = true
		registered.Huma.Middlewares = huma.Middlewares{func(ctx huma.Context, next func(huma.Context)) {
			if err := binding.shape.passedOver(ctx, !facts.Policy.NoSession); err != nil {
				_ = huma.WriteErr(api, ctx, http.StatusBadRequest, err.Error(), err)
				return
			}
			next(ctx)
		}}
	}
	binding.register(layeredAPI{API: api, textChecked: facts.Body.TextChecked, chain: func(operation *huma.Operation, answer func(huma.Context)) http.Handler {
		return layer.Chain(facts)(binding.innermost(layer, facts.Reader, operation, answer))
	}}, registered)
}

// innermost is the last step of an operation's chain. It holds answer, Huma's own work on operation, and
// takes nothing of it from the request, so it answers on any mux that serves the operation's pattern.
// Where Huma reads the request, it gives Huma the bytes that the chain read of the body, so that the
// body is read once.
func (binding Binding) innermost(layer Layer, reader Reader, operation *huma.Operation, answer func(huma.Context)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw []byte
		value := layer.Request(r)
		if value != nil {
			value.writer, value.address = w, r.URL
			if binding.reader != nil {
				request := r
				value.ReadInput = func() (any, error) { return binding.reader(request) }
			}
			raw = value.Raw
			r = r.WithContext(WithRequest(r.Context(), value))
		}
		if !binding.typed {
			binding.handler(w, r)
			return
		}
		asked := r.WithContext(r.Context())
		asked.Header = r.Header.Clone()
		asked.Header.Set("Accept", "application/json")
		if reader != ReadByHuma {
			answer(humago.NewContext(operation, asked, w))
			return
		}
		asked.Body = io.NopCloser(bytes.NewReader(raw))
		answer(readContext{requestContext: humago.NewContext(operation, asked, w), query: r.URL.Query()})
		if value != nil && value.refused && value.DropAnswer != nil {
			value.DropAnswer()
		}
	})
}

// readContext is Huma's view of a request that it reads. Huma's adapter finds a query key by its text in
// the address, so it misses one that is written with an escape and reads a key with no = as "true": the
// values come from the parse that passedOver judged. Huma reads the first value of a key that it splits
// at its commas, so the values of such a list that is given more than once are joined here. The body is
// in memory, and its deadline is the server's.
type readContext struct {
	requestContext
	query url.Values
}

// requestContext is huma.Context by a name that its own method Context does not take.
type requestContext = huma.Context

func (ctx readContext) Unwrap() huma.Context { return ctx.requestContext }

// URL is the address without the key session, which the chain reads and no input declares.
func (ctx readContext) URL() url.URL {
	address := ctx.requestContext.URL()
	if ctx.query.Has("session") {
		declared := maps.Clone(ctx.query)
		declared.Del("session")
		address.RawQuery = declared.Encode()
	}
	return address
}

func (ctx readContext) Query(name string) string { return strings.Join(ctx.query[name], ",") }

func (readContext) SetReadDeadline(time.Time) error { return nil }

// layeredAPI mounts an operation behind the chain that chain builds around Huma's own work on it.
type layeredAPI struct {
	huma.API
	textChecked bool
	chain       func(operation *huma.Operation, answer func(huma.Context)) http.Handler
}

// Unmarshal is the wrapped API's, which is not told the operation whose body it reads.
func (api layeredAPI) Unmarshal(contentType string, data []byte, into any) error {
	if api.textChecked {
		return ReadJSONWithNUL(data, into)
	}
	return api.API.Unmarshal(contentType, data, into)
}

// Config is the wrapped API's, which Huma asks an API for outside the huma.API interface.
func (api layeredAPI) Config() huma.Config {
	configured, ok := api.API.(interface{ Config() huma.Config })
	if !ok {
		return huma.Config{}
	}
	return configured.Config()
}

func (api layeredAPI) Adapter() huma.Adapter {
	return layeredAdapter{Adapter: api.API.Adapter(), chain: api.chain}
}

type layeredAdapter struct {
	huma.Adapter
	chain func(operation *huma.Operation, answer func(huma.Context)) http.Handler
}

func (adapter layeredAdapter) Handle(operation *huma.Operation, answer func(huma.Context)) {
	chain := adapter.chain(operation, answer)
	adapter.Adapter.Handle(operation, func(ctx huma.Context) {
		r, w := humago.Unwrap(ctx)
		chain.ServeHTTP(w, r)
	})
}

// Raw is an answer that Huma writes as its bytes.
type Raw struct {
	Status             int
	ContentType        string `header:"Content-Type" hidden:"true"`
	ETag               string `header:"ETag"`
	CacheControl       string `header:"Cache-Control" hidden:"true"`
	ContentDisposition string `header:"Content-Disposition" hidden:"true"`
	Body               []byte
}

// RawOrJSON is an answer that is JSON or bytes by request: Body holds a T, which Huma writes through its
// JSON format, or a []byte, which Huma writes as it is.
type RawOrJSON[T any] struct {
	JSONOf[T]
	Status             int
	ContentType        string `header:"Content-Type" hidden:"true"`
	ETag               string `header:"ETag"`
	CacheControl       string `header:"Cache-Control" hidden:"true"`
	ContentDisposition string `header:"Content-Disposition" hidden:"true"`
	Body               any
}

// JSONOf names the type of an answer's JSON where the output's Body does not. An output embeds it.
type JSONOf[T any] struct{}

func (JSONOf[T]) jsonType() reflect.Type { return reflect.TypeFor[T]() }

// answerType is the type that output answers as JSON, or nil where it answers only bytes or a stream, or
// nothing.
func answerType(output reflect.Type) (typ reflect.Type, err error) {
	if named, ok := reflect.Zero(output).Interface().(interface{ jsonType() reflect.Type }); ok {
		return named.jsonType(), nil
	}
	body, has := output.FieldByName("Body")
	if !has || body.Type.Kind() == reflect.Func || body.Type == reflect.TypeFor[[]byte]() {
		return nil, nil
	}
	if body.Type.Kind() != reflect.Interface {
		return body.Type, nil
	}
	return nil, fmt.Errorf("the Body of its output %s is an %s, and the output embeds no routing.JSONOf that names its JSON", output, body.Type)
}

// answerTypesAt are the types of the JSON that op states for status: O's own first where status is that of
// op's success, and O's own alone where op states none.
func (op Operation[I, O]) answerTypesAt(status int) ([]reflect.Type, error) {
	own, err := answerType(reflect.TypeFor[O]())
	if err != nil {
		return nil, err
	}
	var types []reflect.Type
	if status == cmp.Or(op.Huma.DefaultStatus, http.StatusOK) {
		types = append(types, own)
	}
	for _, also := range op.Answers.Also {
		if also.Status == status && also.Body != nil {
			types = append(types, reflect.TypeOf(also.Body))
		}
	}
	if types == nil {
		types = append(types, own)
	}
	return types, nil
}

// Stream is an answer whose body function sets its headers and status, then writes and flushes
// each frame through the Huma context's BodyWriter.
type Stream = huma.StreamResponse

// Answer is one decoded answer of an operation: its status and headers, and its output, whose
// body is the JSON answer decoded into the output type's Body, or a raw answer's bytes; for a
// stream, its frames. A JSONOrEvents is one of the two: its Value, or the frames. WriteRecipients is
// the write_recipients member that the server adds to a write's answer, as its JSON, which no output
// type states; it is nil where the answer holds none.
type Answer[O any] struct {
	Status          int
	Header          http.Header
	Output          *O
	Frames          [][]byte
	WriteRecipients json.RawMessage
}

// Decode decodes one answer of op: a refusal (status 400 and above) as a *Problem error; a JSON
// answer into O's Body, refusing a member that Body's type lacks, but for the recipients of a
// write; a raw answer's bytes into a Body of []byte with its content type; a Body of either by its
// content type; a Body that is an any into the first of the forms that op states for the status that has
// every member of the answer, and where none has, Call alone reads the first form; a stream into its
// frames, each ending at a blank line. An answer 204 or 304 has no body, and the output's stays empty.
func (op Operation[I, O]) Decode(status int, header http.Header, body []byte) (Answer[O], error) {
	return op.decode(status, header, body, true)
}

func (op Operation[I, O]) decode(status int, header http.Header, body []byte, strict bool) (Answer[O], error) {
	answer := Answer[O]{Status: status, Header: header}
	if status >= http.StatusBadRequest {
		var refusal refusalform.ErrorBody
		if err := json.Unmarshal(body, &refusal); err != nil {
			return answer, fmt.Errorf("%s %s answered %d with no refusal body: %w", op.Huma.Method, op.Huma.Path, status, err)
		}
		return answer, NewProblem(status, refusal.Code, refusal.Error, json.RawMessage(body), header)
	}
	output := new(O)
	value := reflect.ValueOf(output).Elem()
	if field := value.FieldByName("Status"); field.IsValid() && field.Kind() == reflect.Int {
		field.SetInt(int64(status))
	}
	if field := value.FieldByName("ContentType"); field.IsValid() && field.Kind() == reflect.String {
		field.SetString(header.Get("Content-Type"))
	}
	bodyField := value.FieldByName("Body")
	decodeInto := func(into any, strict bool) error {
		stated := body
		if op.Huma.Method != http.MethodGet {
			stated, answer.WriteRecipients = splitRecipients(body)
		}
		decoder := json.NewDecoder(bytes.NewReader(stated))
		if strict {
			decoder.DisallowUnknownFields()
		}
		if err := decoder.Decode(into); err != nil {
			return fmt.Errorf("%s %s: decode its %d answer into %T: %w", op.Huma.Method, op.Huma.Path, status, into, err)
		}
		return nil
	}
	decodeFirst := func(types []reflect.Type, strict bool) (reflect.Value, error) {
		var refusals []error
		for _, typ := range types {
			decoded := reflect.New(typ)
			err := decodeInto(decoded.Interface(), strict)
			if err == nil {
				return decoded.Elem(), nil
			}
			refusals = append(refusals, err)
		}
		return reflect.Value{}, errors.Join(refusals...)
	}
	media, _, _ := mime.ParseMediaType(header.Get("Content-Type"))
	either, both := any(output).(jsonOrEvents)
	switch {
	case !bodyField.IsValid(), status == http.StatusNoContent, status == http.StatusNotModified:
	case both && media != EventStreamType:
		if err := decodeInto(either.json(), strict); err != nil {
			return answer, err
		}
	case bodyField.Kind() == reflect.Func:
		answer.Frames = splitFrames(body)
	case bodyField.Type() == reflect.TypeFor[[]byte]():
		bodyField.SetBytes(body)
	case bodyField.Kind() == reflect.Interface:
		types, err := op.answerTypesAt(status)
		if err != nil {
			return answer, err
		}
		if media != "application/json" {
			bodyField.Set(reflect.ValueOf(body))
			break
		}
		decoded, err := decodeFirst(types, true)
		if err != nil && !strict {
			decoded, err = decodeFirst(types[:1], false)
		}
		if err != nil {
			return answer, err
		}
		bodyField.Set(decoded)
	default:
		if err := decodeInto(bodyField.Addr().Interface(), strict); err != nil {
			return answer, err
		}
	}
	answer.Output = output
	return answer, nil
}

func splitRecipients(body []byte) (stated, recipients []byte) {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil || members[RecipientsMember] == nil {
		return body, nil
	}
	recipients = members[RecipientsMember]
	delete(members, RecipientsMember)
	stated, err := json.Marshal(members)
	if err != nil {
		return body, nil
	}
	return stated, recipients
}

func splitFrames(body []byte) [][]byte {
	var frames [][]byte
	for len(body) > 0 {
		end := bytes.Index(body, []byte("\n\n"))
		if end < 0 {
			frames = append(frames, body)
			break
		}
		frames = append(frames, body[:end+2])
		body = body[end+2:]
	}
	return frames
}
