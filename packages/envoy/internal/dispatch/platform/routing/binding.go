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
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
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
// for ProblemFor; its error line names operation as its site. Refused is told the refusal that a
// typed handler returned as its error, which Huma writes itself, so that the server keeps the same
// record of it as of one that its own writers write. LeaveOut takes members out of an answer at a
// past time, for the function LeaveOut.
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
	Refused     func(refusal *Problem)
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

// Hooks are what a module gives the chain's checks. Project, DocumentOwner and ID are lookups: the
// layer keeps every decision and every refusal, so no hook gets a writer.
//
// Project is the project the request's path addresses and whether it is private; "" with a nil
// error means the path addresses nothing. DocumentOwner is the project of the document the path
// names, for the hidden-document check. ID resolves the path's hole (id or block_id) from its
// prefix; "" means none starts with it.
//
// A lookup gets the path's values and no request, since the chain also judges a write that nobody has
// sent: whether a caller may write what it reads.
//
// AuthorizeBeforeRun, AuthorizeRequestKey and AuthorizeStoredSuccess hold a keyed write to what its caller may do
// now, before the server answers it from what it stored under the key. The first runs before the check of the
// command bar's run that the write names, and the second before the key is looked up. The third gets the body of
// the stored success, before it is answered again, and answers what this caller gets: that body, or a cut of it.
// An error of any refuses the request, and a nil hook checks nothing.
type Hooks struct {
	Project                func(ctx context.Context, path PathValues) (project string, private bool, err error)
	DocumentOwner          func(ctx context.Context, path PathValues) (project string, private bool, err error)
	ID                     func(ctx context.Context, path PathValues, hole, prefix string) (id string, err error)
	AuthorizeBeforeRun     func(ctx context.Context, request *Request) error
	AuthorizeRequestKey    func(ctx context.Context, request *Request) error
	AuthorizeStoredSuccess func(ctx context.Context, request *Request, stored []byte) (answer []byte, err error)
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
	facts     OperationFacts
	hooks     Hooks
	misstated string
	typed     bool
	handled   bool
	register  func(api huma.API, registered huma.Operation)
	handler   http.HandlerFunc
	reader    func(*http.Request) (any, error)
}

// WithInputReader gives an operation the decoder does not read (OperationFacts.Decoded) its module's
// read of the request, which In.ReadInput calls.
func (binding Binding) WithInputReader(read func(*http.Request) (any, error)) Binding {
	binding.reader = read
	return binding
}

// misstated says where the facts of an operation state another type than its handler has, and is empty
// where they agree. The decoder and the document read the facts, so the first request would meet a
// difference, and the document would stay wrong. An interface holds any stated type.
func misstated(facts OperationFacts, query, body, output reflect.Type) string {
	differs := func(what string, stated, handled reflect.Type) string {
		if stated == handled || handled.Kind() == reflect.Interface {
			return ""
		}
		return fmt.Sprintf("it states the %s %v, and its handler has %v", what, stated, handled)
	}
	typeOf := func(value any) reflect.Type {
		if value == nil {
			return reflect.TypeFor[struct{}]()
		}
		return reflect.TypeOf(value)
	}
	if reason := differs("query", typeOf(facts.Query), query); reason != "" {
		return reason
	}
	switch facts.Body.Kind {
	case BodyNone:
		if reason := differs("body", typeOf(nil), body); reason != "" {
			return reason
		}
	case BodyJSON, BodyUpload:
		if facts.Body.Type == nil {
			break
		}
		if reason := differs("body", typeOf(facts.Body.Type), body); reason != "" {
			return reason
		}
	case BodyStateUnion, BodyKindUnion:
		for _, arm := range slices.Sorted(maps.Keys(facts.Body.Arms)) {
			if reason := differs("body "+arm, facts.Body.Arms[arm], body); reason != "" {
				return reason
			}
		}
	}
	if output.Kind() != reflect.Struct || facts.Answers.Response == nil {
		return ""
	}
	answer, given := output.FieldByName("Body")
	if !given || answer.Type.Kind() == reflect.Func || answer.Type == reflect.TypeFor[[]byte]() {
		return ""
	}
	handled := answer.Type
	if facts.Answers.Nullable && handled.Kind() == reflect.Pointer {
		handled = handled.Elem()
	}
	return differs("answer", typeOf(facts.Answers.Response), handled)
}

// Bind binds a typed operation to its handler, which reads only its input and returns its output
// or an error.
func Bind[Q, B, O any](op Operation[In[Q, B], O], h func(context.Context, *In[Q, B]) (*O, error), hooks Hooks) Binding {
	facts := op.Facts()
	return Binding{facts: facts, hooks: hooks, misstated: misstated(facts, reflect.TypeFor[Q](), reflect.TypeFor[B](), reflect.TypeFor[O]()), typed: true, handled: h != nil, register: func(api huma.API, registered huma.Operation) {
		huma.Register(api, registered, func(ctx context.Context, _ *In[Q, B]) (*O, error) {
			request, ok := RequestOf(ctx)
			if !ok {
				return nil, fmt.Errorf("%s %s: the request reached its handler with no request value", facts.Ref.Method, facts.Ref.Path)
			}
			output, err := h(ctx, &In[Q, B]{request: request})
			if refusal, refused := errors.AsType[*Problem](err); refused {
				if refusal.code == "" {
					return nil, fmt.Errorf("the handler answered an error that Huma made, %d %q, which has no code of the API", refusal.status, refusal.message)
				}
				if request.Refused != nil {
					request.Refused(refusal)
				}
			}
			return output, err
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

// Hooks are what the binding's module gives the chain.
func (binding Binding) Hooks() Hooks { return binding.hooks }

// Handled reports whether the binding was given a handler, for the composition's refusal of one
// that was not.
func (binding Binding) Handled() bool { return binding.handled }

// Layer is what the composition gives the policy layer: the chain that the server builds for an
// operation; its read of a request into the request value; and which hooks a policy reads. Chain gets
// the operation as it is registered at the version served, since the server reads the version and the
// pattern from its path. TestHooks is the server's test-hooks flag, without which Compose serves no
// test hook.
type Layer struct {
	Chain     func(OperationFacts) func(http.Handler) http.Handler
	Request   func(*http.Request) *Request
	Needs     func(OperationFacts) HookNeeds
	TestHooks bool
}

// Compose registers each binding on api behind the policy layer, at each version of the API that
// serves its operation. Before it serves anything, it refuses a binding whose form or types do not match
// its operation, and one that lacks a lookup its policy reads, so no nil lookup is reached at request
// time.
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
		case facts.Decoded() && binding.reader != nil:
			return fmt.Errorf("%s %s of module %s: the decoder reads its request, and its binding gives an input reader too",
				facts.Ref.Method, facts.Ref.Path, facts.Module)
		}
		if binding.misstated != "" {
			return fmt.Errorf("%s %s of module %s: %s", facts.Ref.Method, facts.Ref.Path, facts.Module, binding.misstated)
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
			if registered, served := binding.facts.Registration(version); served {
				binding.serve(api, layer, registered)
			}
		}
	}
	return nil
}

func (binding Binding) serve(api huma.API, layer Layer, registered huma.Operation) {
	facts := binding.facts
	facts.Huma = registered
	registered.RequestBody = nil
	binding.register(layeredAPI{API: api, chain: func(operation *huma.Operation, answer func(huma.Context)) http.Handler {
		return layer.Chain(facts)(binding.innermost(layer, operation, answer))
	}}, registered)
}

// innermost is the last step of an operation's chain. It holds answer, Huma's own work on operation, and
// takes nothing of it from the request, so it answers on any mux that serves the operation's pattern.
func (binding Binding) innermost(layer Layer, operation *huma.Operation, answer func(huma.Context)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if value := layer.Request(r); value != nil {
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
		asked := r.WithContext(r.Context())
		asked.Header = r.Header.Clone()
		asked.Header.Set("Accept", "application/json")
		answer(humago.NewContext(operation, asked, w))
	})
}

// layeredAPI mounts an operation behind the chain that chain builds around Huma's own work on it.
type layeredAPI struct {
	huma.API
	chain func(operation *huma.Operation, answer func(huma.Context)) http.Handler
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
// stream, its frames. WriteRecipients is the write_recipients member that the server adds to a
// write's answer, as its JSON, which no output type states; it is nil where the answer holds none.
type Answer[O any] struct {
	Status          int
	Header          http.Header
	Output          *O
	Frames          [][]byte
	WriteRecipients json.RawMessage
}

// Decode decodes one answer of op: a refusal as a *Problem error, which is an answer of status 400 and above
// or a problem of any status, as a repeat is answered whose first answer is not kept; a JSON
// answer into O's Body, refusing a member that Body's type lacks, but for the recipients of a
// write; a raw answer's bytes into a Body of []byte with its content type; a Body of either by its
// content type; a stream into its frames, each ending at a blank line. An answer 204 or 304 has no
// body, and the output's stays empty.
func (op Operation[I, O]) Decode(status int, header http.Header, body []byte) (Answer[O], error) {
	return op.decode(status, header, body, true)
}

func (op Operation[I, O]) decode(status int, header http.Header, body []byte, strict bool) (Answer[O], error) {
	answer := Answer[O]{Status: status, Header: header}
	if media, _, _ := mime.ParseMediaType(header.Get("Content-Type")); status >= http.StatusBadRequest || media == "application/problem+json" {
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
	case !bodyField.IsValid(), status == http.StatusNoContent, status == http.StatusNotModified:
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

// Upload is the body of a Call that sends a file: a multipart form of the file and of the members of
// Fields, a value of the operation's body type, but those that are null. An operation package outside
// internal names this type and UploadFile for its clients by aliases, as it names its inputs.
type Upload struct {
	Fields any
	File   UploadFile
}

func (upload Upload) form() (encoded io.Reader, contentType string, err error) {
	members := map[string]json.RawMessage{}
	fields, err := json.Marshal(upload.Fields)
	if err != nil {
		return nil, "", err
	}
	if err := json.Unmarshal(fields, &members); err != nil {
		return nil, "", fmt.Errorf("its fields are no JSON object: %w", err)
	}
	var written bytes.Buffer
	parts := multipart.NewWriter(&written)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		value := string(members[name])
		if value == "null" {
			continue
		}
		if value[0] == '"' {
			if err := json.Unmarshal(members[name], &value); err != nil {
				return nil, "", err
			}
		}
		if err := parts.WriteField(name, value); err != nil {
			return nil, "", err
		}
	}
	file, err := parts.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {multipart.FileContentDisposition("file", upload.File.Name)},
		"Content-Type":        {cmp.Or(upload.File.ContentType, "application/octet-stream")},
	})
	if err != nil {
		return nil, "", err
	}
	if _, err := file.Write(upload.File.Content); err != nil {
		return nil, "", err
	}
	return &written, parts.FormDataContentType(), parts.Close()
}

func encodeBody(body any) (encoded io.Reader, contentType string, err error) {
	switch body := body.(type) {
	case nil:
		return nil, "", nil
	case Upload:
		return body.form()
	}
	written, err := json.Marshal(body)
	return bytes.NewReader(written), "application/json", err
}

// Call sends op to the server at base, at its /api/v2 path: the path values in the pattern's order,
// query (a value of op's query type) and body, a value sent as JSON or an Upload. query's zero
// members are left out, but a pointer to a zero value is sent, and so is a false whose default is true. It decodes the answer as Decode does, but
// passes over a member that the output type lacks, at any depth, since a server newer than the
// client can add one. A test calls through apptest.Call, which refuses such a member.
func (op Operation[I, O]) Call(ctx context.Context, client *http.Client, base string, path []string, query any, body any) (Answer[O], error) {
	refuse := func(err error) (Answer[O], error) {
		return Answer[O]{}, fmt.Errorf("%s %s: %w", op.Huma.Method, op.Huma.Path, err)
	}
	if reflect.TypeOf(query) != reflect.TypeOf(op.Query) {
		return refuse(fmt.Errorf("its query is a %T, and the call gave a %T", op.Query, query))
	}
	target, err := fillPath(servedPath(op.Policy, op.Huma.Path, 2), path)
	if err != nil {
		return refuse(err)
	}
	values, err := encodeQuery(query)
	if err != nil {
		return refuse(err)
	}
	encoded, contentType, err := encodeBody(body)
	if err != nil {
		return refuse(fmt.Errorf("encode its body: %w", err))
	}
	address := strings.TrimSuffix(base, "/") + target
	if asked := values.Encode(); asked != "" {
		address += "?" + asked
	}
	request, err := http.NewRequestWithContext(ctx, op.Huma.Method, address, encoded)
	if err != nil {
		return refuse(err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := client.Do(request)
	if err != nil {
		return refuse(err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	if err != nil {
		return refuse(fmt.Errorf("read its answer: %w", err))
	}
	return op.decode(response.StatusCode, response.Header, read, false)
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
			sent := !member.IsZero() || member.Kind() == reflect.Bool && field.HasFallback && field.Fallback.Bool()
			if sent && member.Kind() == reflect.Pointer {
				member = member.Elem()
			}
			if sent {
				values.Add(field.Key, formatQueryScalar(member))
			}
		}
	}
	return values, nil
}

func formatQueryScalar(value reflect.Value) string {
	if at, ok := value.Interface().(time.Time); ok {
		return at.Format(time.RFC3339Nano)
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
