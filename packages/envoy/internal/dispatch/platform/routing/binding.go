package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

// Request is what the chain read of one request before the operation's handler, which a typed
// handler reads through In: the decoder's read, the path values, the headers, the API version and
// the caller resolver. Huma hands a typed handler a context alone, so the chain puts the value
// there (WithRequest); a handler outside package api that takes the request itself reads it from
// the request's context (RequestOf).
//
// PathValue is the request's own PathValue. ReadInput is the input reader a module declares for a
// request the decoder does not read. ErrorWriter answers an error as the server's error writer
// does, for WriteError. Problem is the server's refusal for an error that a typed handler returned,
// for ProblemFor; its error line names operation as its site. LeaveOut takes members out of an
// answer at a past time, for the function LeaveOut.
type Request struct {
	Query       any
	Values      map[string][]string
	Body        any
	Members     map[string]json.RawMessage
	Raw         []byte
	File        *UploadFile
	MediaType   string
	PathValue   func(name string) string
	Headers     http.Header
	Version     int
	Callers     Callers
	ReadInput   func() (any, error)
	ErrorWriter func(w http.ResponseWriter, r *http.Request, err error)
	Problem     func(ctx context.Context, operation string, err error) *Problem
	LeaveOut    func(members ...string)

	writer http.ResponseWriter
}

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
// Optional is the caller if the request names one. From is the caller checked against an actor the
// body supplies. Person is the acting person, after its scope check. Admitted is the caller the
// route's gate admitted, and whether it is a person at a browser. Principal is the verified
// principal that a browser's sign-in names for person: served is false where the deployment's
// sign-in names none. Viewer is what the admitted caller sees on ctx, the request's context or one
// made from it: the viewer the sight gate read, where it read one.
type Callers struct {
	Optional  func() (any, bool, error)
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
		var present bool
		var err error
		callers.Optional = func() (any, bool, error) {
			once.Do(func() { caller, present, err = optional() })
			return caller, present, err
		}
	}
	if person != nil {
		callers.Person = sync.OnceValues(person)
	}
	return callers
}

// In is a typed operation's input. Its one field is unexported, so Huma reads no parameter and
// no body for it: the chain's decoder has read the request, and In reads that read.
type In[Q, B any] struct {
	request *Request
}

// Query is the decoder's query value; it panics where the operation declares another type.
func (in *In[Q, B]) Query() Q {
	return held[Q](in.request.Query, "query")
}

// Body is the decoder's body value, a union's arm for a union body, and the zero B where the
// request carries none.
func (in *In[Q, B]) Body() B {
	return held[B](in.request.Body, "body")
}

func held[T any](value any, part string) T {
	if value == nil {
		var zero T
		return zero
	}
	typed, ok := value.(T)
	if !ok {
		panic(fmt.Sprintf("the decoder read a %s of %T, and the operation declares %T", part, value, *new(T)))
	}
	return typed
}

// Values are the query's values by key, as the request sent them.
func (in *In[Q, B]) Values() map[string][]string { return in.request.Values }

// Members are the body's top-level members as the request sent them, so a handler can tell a member
// that is null from one that is absent.
func (in *In[Q, B]) Members() map[string]json.RawMessage { return in.request.Members }

// Raw is the body's bytes.
func (in *In[Q, B]) Raw() []byte { return in.request.Raw }

// MediaType is the body's media type without its parameters, and empty where the decoder read no
// body.
func (in *In[Q, B]) MediaType() string { return in.request.MediaType }

// Path is the value of the path's wildcard name.
func (in *In[Q, B]) Path(name string) string { return in.request.PathValue(name) }

// Header is the first value of the request's header name.
func (in *In[Q, B]) Header(name string) string { return in.request.Headers.Get(name) }

// Version is the version of the API that the request was sent to, 1 or 2.
func (in *In[Q, B]) Version() int { return in.request.Version }

// Callers resolves the request's caller.
func (in *In[Q, B]) Callers() Callers { return in.request.Callers }

// ReadInput is the module's own read of a request the decoder does not read (WithInputReader),
// made when the handler asks, so its refusal comes after each one the handler gives before.
func (in *In[Q, B]) ReadInput() (any, error) {
	if in.request.ReadInput == nil {
		return nil, errors.New("the operation's request is read by the decoder, and its binding has no input reader")
	}
	return in.request.ReadInput()
}

// File is the file of an upload, and zero where the request carries none.
func (in *In[Q, B]) File() UploadFile {
	if in.request.File == nil {
		return UploadFile{}
	}
	return *in.request.File
}

// Hooks are a module's lookups that the chain's checks read; the layer keeps every decision and
// every refusal, so no hook gets a writer.
//
// Project is the project the request's path addresses and whether it is private; "" with a nil
// error means the path addresses nothing. DocumentOwner is the project of the document the path
// names, for the hidden-document check. ID resolves the path's hole (id or block_id) from its
// prefix; "" means none starts with it.
//
// A hook gets the path's values and no request, since the chain also judges a call that nobody has
// sent (POST /api/v2/me/capabilities/check).
type Hooks struct {
	Project       func(ctx context.Context, path PathValues) (project string, private bool, err error)
	DocumentOwner func(ctx context.Context, path PathValues) (project string, private bool, err error)
	ID            func(ctx context.Context, path PathValues, hole, prefix string) (id string, err error)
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
	hooks    Hooks
	typed    bool
	handled  bool
	register func(api huma.API, registered huma.Operation)
	handler  http.HandlerFunc
	reader   func(*http.Request) (any, error)
}

// WithInputReader gives an operation the decoder does not read (OperationFacts.Decoded) its module's
// read of the request, which In.ReadInput calls.
func (binding Binding) WithInputReader(read func(*http.Request) (any, error)) Binding {
	binding.reader = read
	return binding
}

// Bind binds a typed operation to its handler, which reads only its input and returns its output
// or an error.
func Bind[Q, B, O any](op Operation[In[Q, B], O], h func(context.Context, *In[Q, B]) (*O, error), hooks Hooks) Binding {
	facts := op.Facts()
	return Binding{facts: facts, hooks: hooks, typed: true, handled: h != nil, register: func(api huma.API, registered huma.Operation) {
		huma.Register(api, registered, func(ctx context.Context, _ *In[Q, B]) (*O, error) {
			request, ok := RequestOf(ctx)
			if !ok {
				return nil, fmt.Errorf("%s %s: the request reached its handler with no request value", facts.Ref.Method, facts.Ref.Path)
			}
			return h(ctx, &In[Q, B]{request: request})
		})
	}}
}

// BindHandler binds a generated operation to a handler that takes the request and the writer the
// chain gives it; Huma's own read and write steps never run.
func BindHandler[I, O any](op Operation[I, O], h http.HandlerFunc, hooks Hooks) Binding {
	facts := op.Facts()
	return Binding{facts: facts, hooks: hooks, handled: h != nil, handler: h, register: func(api huma.API, registered huma.Operation) {
		huma.Register(api, registered, func(context.Context, *I) (*O, error) {
			return nil, fmt.Errorf("%s %s: Huma reached the handler step of a generated operation", facts.Ref.Method, facts.Ref.Path)
		})
	}}
}

// Facts are the facts of the operation that is bound.
func (binding Binding) Facts() OperationFacts { return binding.facts }

// Hooks are the lookups that the binding's module gives.
func (binding Binding) Hooks() Hooks { return binding.hooks }

// Handled reports whether the binding was given a handler, for the composition's refusal of one
// that was not.
func (binding Binding) Handled() bool { return binding.handled }

// Layer is what the composition gives the policy layer: the chain that the server builds for an
// operation's policy and its binding's hooks; its read of a request into the request value; and
// which hooks a policy reads. Chain and Request get the operation as it is registered at the version
// served, since the server reads the version and the pattern from its path. TestHooks is the
// server's test-hooks flag, without which Compose serves no test hook.
type Layer struct {
	Chain     func(OperationFacts, Hooks) func(http.Handler) http.Handler
	Request   func(r *http.Request, facts OperationFacts) *Request
	Needs     func(OperationFacts) HookNeeds
	TestHooks bool
}

const layerMetadata = "routing.layer"

type nextKey struct{}

type humaNext struct {
	operation *huma.Operation
	next      func(huma.Context)
}

// Compose registers each binding on api at version behind the policy layer. Before it serves
// anything, it refuses a binding whose form does not match its operation, and one that lacks a
// hook its policy reads, so no nil hook is reached at request time. It reports the operations it
// served.
//
// A typed operation runs on the chain's writer with Accept: application/json, since the server
// answers JSON whatever the client accepts. Two operations of one served path are the mux's to
// refuse.
func Compose(api huma.API, version int, layer Layer, bindings []Binding) ([]OperationRef, error) {
	for _, binding := range bindings {
		facts := binding.facts
		switch {
		case binding.typed && facts.Generated:
			return nil, fmt.Errorf("%s %s of module %s is generated and bound to a typed handler: bind it with BindHandler",
				facts.Ref.Method, facts.Ref.Path, facts.Module)
		case !binding.typed && !facts.Generated:
			return nil, fmt.Errorf("%s %s of module %s is bound with BindHandler and was not made with Generated: bind it with Bind",
				facts.Ref.Method, facts.Ref.Path, facts.Module)
		}
		switch {
		case binding.typed && facts.needsReader() && binding.reader == nil:
			return nil, fmt.Errorf("%s %s of module %s: the decoder does not read its request, and its binding gives no input reader (WithInputReader)",
				facts.Ref.Method, facts.Ref.Path, facts.Module)
		case facts.Decoded() && binding.reader != nil:
			return nil, fmt.Errorf("%s %s of module %s: the decoder reads its request, and its binding gives an input reader too",
				facts.Ref.Method, facts.Ref.Path, facts.Module)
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
				return nil, fmt.Errorf("%s %s of module %s: its policy reads the %s hook, and its binding gives none",
					facts.Ref.Method, facts.Ref.Path, facts.Module, hook.name)
			}
		}
	}
	api.UseMiddleware(policyLayer)
	var served []OperationRef
	for _, binding := range bindings {
		if binding.facts.Policy.TestHook && !layer.TestHooks {
			continue
		}
		registered, ok := binding.facts.Registration(version)
		if !ok {
			continue
		}
		if registered.Metadata == nil {
			registered.Metadata = map[string]any{}
		}
		facts := binding.facts
		facts.Huma = registered
		registered.Metadata[layerMetadata] = layer.Chain(facts, binding.hooks)(binding.innermost(layer, facts))
		// Dispatch has decoded the request; its document schema must not make Huma read it again.
		registered.RequestBody = nil
		binding.register(api, registered)
		served = append(served, binding.facts.Ref)
	}
	return served, nil
}

func (binding Binding) innermost(layer Layer, facts OperationFacts) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if value := layer.Request(r, facts); value != nil {
			value.writer = w
			if binding.reader != nil {
				request := r
				value.ReadInput = func() (any, error) { return binding.reader(request) }
			}
			r = r.WithContext(WithRequest(r.Context(), value))
		}
		if !binding.typed {
			binding.handler(w, r)
			return
		}
		step := r.Context().Value(nextKey{}).(humaNext)
		r.Header.Set("Accept", "application/json")
		step.next(humago.NewContext(step.operation, r, w))
	})
}

func policyLayer(ctx huma.Context, next func(huma.Context)) {
	operation := ctx.Operation()
	chain := operation.Metadata[layerMetadata].(http.Handler)
	r, w := humago.Unwrap(ctx)
	chain.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), nextKey{}, humaNext{operation: operation, next: next})))
}

// Raw is an answer that Huma writes as its bytes.
type Raw struct {
	Status             int
	ContentType        string `header:"Content-Type" hidden:"true"`
	ETag               string `header:"ETag"`
	CacheControl       string `header:"Cache-Control"`
	ContentDisposition string `header:"Content-Disposition"`
	Body               []byte
}

// RawOrJSON is an answer that is JSON or bytes by request: Body holds a value of the operation's
// JSON answer type (its AnswerSet's Response), which Huma writes through its JSON format, or a
// []byte, which Huma writes as it is.
type RawOrJSON struct {
	Status             int
	ContentType        string `header:"Content-Type" hidden:"true"`
	ETag               string `header:"ETag"`
	CacheControl       string `header:"Cache-Control"`
	ContentDisposition string `header:"Content-Disposition"`
	Body               any
}

// Stream is an answer whose body function sets its headers and status, then writes and flushes
// each frame through the Huma context's BodyWriter.
type Stream = huma.StreamResponse

// Answer is one decoded answer of an operation: its status and headers, and its output, whose
// body is the JSON answer decoded into the output type's Body, or a raw answer's bytes; for a
// stream, its frames, and, from Call, the byte offset at which each read of the answer ended,
// which is where the server flushed. WriteRecipients is the write_recipients member that the server
// adds to a write's answer, as its JSON, which no output type states; it is nil where the answer
// holds none.
type Answer[O any] struct {
	Status          int
	Header          http.Header
	Output          *O
	Frames          [][]byte
	Flushes         []int
	WriteRecipients json.RawMessage
}

// Decode decodes one answer of op: a refusal (status 400 and above) as a *Problem error; a JSON
// answer into O's Body, refusing a member that Body's type lacks, but for the recipients of a
// write; a raw answer's bytes into a Body of []byte with its content type; a Body of either by its
// content type; a stream into its frames, each ending at a blank line.
func (op Operation[I, O]) Decode(status int, header http.Header, body []byte) (Answer[O], error) {
	return op.decode(status, header, body, true)
}

func (op Operation[I, O]) decode(status int, header http.Header, body []byte, strict bool) (Answer[O], error) {
	answer := Answer[O]{Status: status, Header: header}
	if status >= http.StatusBadRequest {
		var refusal ErrorBody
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
	decodeInto := func(into any) error {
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
	switch {
	case !bodyField.IsValid():
	case bodyField.Kind() == reflect.Func:
		answer.Frames = splitFrames(body)
	case bodyField.Type() == reflect.TypeFor[[]byte]():
		bodyField.SetBytes(body)
	case bodyField.Kind() == reflect.Interface:
		media, _, _ := mime.ParseMediaType(header.Get("Content-Type"))
		if media != "application/json" || op.Answers.Response == nil {
			bodyField.Set(reflect.ValueOf(body))
			break
		}
		decoded := reflect.New(reflect.TypeOf(op.Answers.Response))
		if err := decodeInto(decoded.Interface()); err != nil {
			return answer, err
		}
		bodyField.Set(decoded.Elem())
	default:
		if err := decodeInto(bodyField.Addr().Interface()); err != nil {
			return answer, err
		}
	}
	answer.Output = output
	return answer, nil
}

func splitRecipients(body []byte) (stated, recipients []byte) {
	const member = "write_recipients"
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) != nil || members[member] == nil {
		return body, nil
	}
	recipients = members[member]
	delete(members, member)
	stated, err := json.Marshal(members)
	if err != nil {
		return body, nil
	}
	return stated, recipients
}

// Call sends op to the server at base, at its /api/v2 path: the path values in the pattern's order,
// query (a value of op's query type) and a JSON body. It decodes the answer as Decode does, but
// passes over a member that the output type lacks, at any depth, since a server newer than the
// client can add one. A test calls through apptest.Call, which refuses such a member.
func (op Operation[I, O]) Call(ctx context.Context, client *http.Client, base string, path []string, query any, body any) (Answer[O], error) {
	refuse := func(format string, args ...any) (Answer[O], error) {
		return Answer[O]{}, fmt.Errorf("%s %s: %s", op.Huma.Method, op.Huma.Path, fmt.Sprintf(format, args...))
	}
	if reflect.TypeOf(query) != reflect.TypeOf(op.Query) {
		return refuse("its query is a %T, and the call gave a %T", op.Query, query)
	}
	target, err := fillPath(servedPath(op.Policy, op.Huma.Path, 2), path)
	if err != nil {
		return refuse("%v", err)
	}
	values, err := encodeQuery(query)
	if err != nil {
		return refuse("%v", err)
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return refuse("encode its body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	address := strings.TrimSuffix(base, "/") + target
	if encoded := values.Encode(); encoded != "" {
		address += "?" + encoded
	}
	request, err := http.NewRequestWithContext(ctx, op.Huma.Method, address, reader)
	if err != nil {
		return refuse("%v", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return refuse("%v", err)
	}
	defer response.Body.Close()
	var read []byte
	var flushes []int
	buffer := make([]byte, 32<<10)
	for {
		n, err := response.Body.Read(buffer)
		if n > 0 {
			read = append(read, buffer[:n]...)
			flushes = append(flushes, len(read))
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return refuse("read its answer: %v", err)
		}
	}
	answer, err := op.decode(response.StatusCode, response.Header, read, false)
	if answer.Frames != nil {
		answer.Flushes = flushes
	}
	return answer, err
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

func fillPath(pattern string, values []string) (string, error) {
	segments := strings.Split(pattern, "/")
	next := 0
	for index, segment := range segments {
		if !strings.HasPrefix(segment, "{") || !strings.HasSuffix(segment, "}") {
			continue
		}
		if next == len(values) {
			return "", fmt.Errorf("the pattern holds more path values than the %d the call gave", len(values))
		}
		segments[index] = url.PathEscape(values[next])
		next++
	}
	if next != len(values) {
		return "", fmt.Errorf("the pattern holds %d path values, and the call gave %d", next, len(values))
	}
	return strings.Join(segments, "/"), nil
}

func encodeQuery(query any) (url.Values, error) {
	values := url.Values{}
	if query == nil {
		return values, nil
	}
	schema, err := CompileQuery(reflect.TypeOf(query))
	if err != nil {
		return nil, err
	}
	value := reflect.ValueOf(query)
	for _, field := range schema.Fields {
		member := value.FieldByIndex(field.Index)
		switch field.Kind {
		case QueryFilterValue:
			filter := reflect.New(member.Type())
			filter.Elem().Set(member)
			set, none, held := filter.Interface().(interface {
				FilterParts() (set, none *bool, value reflect.Value)
			}).FilterParts()
			switch {
			case *none:
				values.Add(field.Key, QueryNone)
			case *set:
				values.Add(field.Key, formatQueryScalar(held))
			}
		case QuerySortValue:
			if sort := member.Interface().(QuerySort); sort.Field != "" {
				values.Add(field.Key, map[bool]string{true: "-"}[sort.Descending]+sort.Field)
			}
		case QueryList:
			var each []string
			for index := range member.Len() {
				each = append(each, formatQueryScalar(member.Index(index)))
			}
			if field.Comma && len(each) > 0 {
				each = []string{strings.Join(each, ",")}
			}
			values[field.Key] = append(values[field.Key], each...)
		default:
			for member.Kind() == reflect.Pointer && !member.IsNil() {
				member = member.Elem()
			}
			if !member.IsZero() {
				values.Add(field.Key, formatQueryScalar(member))
			}
		}
	}
	return values, nil
}

func formatQueryScalar(value reflect.Value) string {
	if at, ok := value.Interface().(time.Time); ok {
		return at.Format(time.RFC3339)
	}
	switch value.Kind() {
	case reflect.String:
		return value.String()
	case reflect.Bool:
		return strconv.FormatBool(value.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(value.Int(), 10)
	}
	panic(errors.New("the query model reads no " + value.Type().String() + " value"))
}
