package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

type boundQuery struct {
	Limit int    `query:"limit"`
	State string `query:"state"`
}

type boundBody struct {
	Title string `json:"title"`
}

type boundAnswer struct {
	Query     boundQuery `json:"query"`
	Title     string     `json:"title"`
	Values    []string   `json:"values"`
	Member    string     `json:"member"`
	Raw       string     `json:"raw"`
	File      string     `json:"file"`
	MediaType string     `json:"media_type"`
	ID        string     `json:"id"`
	IfMatch   string     `json:"if_match"`
	Version   int        `json:"version"`
	Caller    string     `json:"caller"`
}

type boundOutput struct {
	Status int
	ETag   string `header:"ETag"`
	Body   boundAnswer
}

type boundInput = In[boundQuery, boundBody]

func boundOperation(path string) Operation[boundInput, boundOutput] {
	return Operation[boundInput, boundOutput]{
		Huma:  huma.Operation{Method: http.MethodPost, Path: path},
		Query: boundQuery{},
		Body:  RequestBody{Kind: BodyJSON, Type: boundBody{}},
	}
}

// TestTheCompositionRefusesAnOperationThatStatesOtherTypesThanItsHandlers: the decoder and the
// document read the types that an operation states, and its handler the ones it is compiled with.
func TestTheCompositionRefusesAnOperationThatStatesOtherTypesThanItsHandlers(t *testing.T) {
	t.Parallel()
	composed := func(binding Binding) error {
		return Compose(humago.New(http.NewServeMux(), huma.DefaultConfig("routing test", "1")), testLayer(nil, func(*http.Request) *Request { return &Request{} }, nil), []Binding{binding})
	}
	bound := func(change func(*Operation[boundInput, boundOutput])) Binding {
		operation := boundOperation("/stated")
		operation.Answers.Response = boundAnswer{}
		change(&operation)
		return Bind(operation, func(context.Context, *boundInput) (*boundOutput, error) { return &boundOutput{}, nil }, Hooks{})
	}
	type pointerOutput struct{ Body *boundAnswer }
	nullable := func(stated bool) Binding {
		return Bind(Operation[In[struct{}, struct{}], pointerOutput]{
			Huma: huma.Operation{Method: http.MethodGet, Path: "/stated"}, Answers: AnswerSet{Response: boundAnswer{}, Nullable: stated},
		}, func(context.Context, *In[struct{}, struct{}]) (*pointerOutput, error) { return &pointerOutput{}, nil }, Hooks{})
	}
	for _, c := range []struct {
		name    string
		binding Binding
		refusal string
	}{
		{"its handler's types", bound(func(*Operation[boundInput, boundOutput]) {}), ""},
		{"another query", bound(func(op *Operation[boundInput, boundOutput]) { op.Query = boundBody{} }), "it states the query routing.boundBody, and its handler has routing.boundQuery"},
		{"no query", bound(func(op *Operation[boundInput, boundOutput]) { op.Query = nil }), "it states the query struct {}, and its handler has routing.boundQuery"},
		{"another body", bound(func(op *Operation[boundInput, boundOutput]) { op.Body.Type = boundQuery{} }), "it states the body routing.boundQuery, and its handler has routing.boundBody"},
		{"no body", bound(func(op *Operation[boundInput, boundOutput]) { op.Body = RequestBody{} }), "it states the body struct {}, and its handler has routing.boundBody"},
		{"a union with an arm of another type", bound(func(op *Operation[boundInput, boundOutput]) {
			op.Body = RequestBody{Kind: BodyStateUnion, Arms: map[string]reflect.Type{"dry": reflect.TypeFor[boundBody](), "wet": reflect.TypeFor[boundQuery]()}}
		}), "it states the body wet routing.boundQuery, and its handler has routing.boundBody"},
		{"another answer", bound(func(op *Operation[boundInput, boundOutput]) { op.Answers.Response = boundBody{} }), "it states the answer routing.boundBody, and its handler has routing.boundAnswer"},
		{"an answer that can be null", nullable(true), ""},
		{"an answer that it does not state as null", nullable(false), "it states the answer routing.boundAnswer, and its handler has *routing.boundAnswer"},
	} {
		if err := composed(c.binding); (err == nil) != (c.refusal == "") || err != nil && !strings.HasSuffix(err.Error(), c.refusal) {
			t.Errorf("an operation that states %s is refused with %v, want %q", c.name, err, c.refusal)
		}
	}
}

type chainOf = func(OperationFacts) func(http.Handler) http.Handler

func serve(t *testing.T, chain chainOf, request func(*http.Request) *Request, bindings ...Binding) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(compose(t, chain, request, bindings...))
	t.Cleanup(server.Close)
	return server
}

func compose(t *testing.T, chain chainOf, request func(*http.Request) *Request, bindings ...Binding) *http.ServeMux {
	t.Helper()
	mux := http.NewServeMux()
	config := huma.DefaultConfig("routing test", "1")
	config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
	config.CreateHooks = nil
	config.Formats = maps.Clone(config.Formats)
	config.Formats["application/x-other"] = huma.Format{
		Marshal:   func(w io.Writer, _ any) error { _, err := io.WriteString(w, "other"); return err },
		Unmarshal: json.Unmarshal,
	}
	if err := Compose(humago.New(mux, config), testLayer(chain, request, nil), bindings); err != nil {
		t.Fatal(err)
	}
	return mux
}

func testLayer(chain chainOf, request func(*http.Request) *Request, needs func(OperationFacts) HookNeeds) Layer {
	if chain == nil {
		chain = func(OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		}
	}
	if needs == nil {
		needs = func(OperationFacts) HookNeeds { return HookNeeds{} }
	}
	return Layer{Chain: chain, Request: request, Needs: needs}
}

func send(t *testing.T, method, url string, header http.Header) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = header
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header, body
}

func TestABoundOperationReadsItsRequestValue(t *testing.T) {
	t.Parallel()
	op := boundOperation("/bound/{id}")
	binding := Bind(op, func(_ context.Context, in *boundInput) (*boundOutput, error) {
		caller, _, err := in.Callers().Optional()
		if err != nil {
			return nil, err
		}
		answer := boundAnswer{
			Query: in.Query(), Title: in.Body().Title, Values: in.Values()["state"], Member: string(in.Members()["title"]),
			Raw: string(in.Raw()), File: in.File().Name, MediaType: in.MediaType(), ID: in.Path("id"),
			IfMatch: in.Header("If-Match"), Version: in.Version(), Caller: caller.(string),
		}
		return &boundOutput{Status: http.StatusCreated, ETag: `"v1"`, Body: answer}, nil
	}, Hooks{})

	server := serve(t, nil, func(r *http.Request) *Request {
		return &Request{
			Query:     boundQuery{Limit: 3, State: "open"},
			Values:    map[string][]string{"state": {"open"}},
			Body:      boundBody{Title: "a & b"},
			Members:   map[string]json.RawMessage{"title": json.RawMessage(`"a & b"`)},
			Raw:       []byte(`{"title":"a & b"}`),
			File:      &UploadFile{Name: "notes.txt"},
			MediaType: "application/json",
			PathValue: r.PathValue,
			Headers:   http.Header{"If-Match": r.Header["If-Match"]},
			Version:   2,
			Callers:   NewCallers(func() (any, bool, error) { return "ada", true, nil }, nil, nil),
		}
	}, binding)

	status, header, body := send(t, http.MethodPost, server.URL+"/api/v2/bound/ISS-1", http.Header{"If-Match": {`"v0"`}})
	if status != http.StatusCreated || header.Get("ETag") != `"v1"` {
		t.Fatalf("the answer is %d with ETag %q: %s, want 201 with the handler's ETag", status, header.Get("ETag"), body)
	}
	var got boundAnswer
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	want := boundAnswer{
		Query: boundQuery{Limit: 3, State: "open"}, Title: "a & b", Values: []string{"open"}, Member: `"a & b"`,
		Raw: `{"title":"a & b"}`, File: "notes.txt", MediaType: "application/json", ID: "ISS-1", IfMatch: `"v0"`,
		Version: 2, Caller: "ada",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the handler read %+v, want %+v", got, want)
	}
	if _, served := Bind(boundOperation("/bound"), nil, Hooks{}).Facts().Registration(1); !served {
		t.Error("an operation of both versions is not served at /api/v1")
	}
}

func TestABoundOperationWithNoRequestValueAnswers500(t *testing.T) {
	t.Parallel()
	called := false
	binding := Bind(boundOperation("/bound"), func(context.Context, *boundInput) (*boundOutput, error) {
		called = true
		return &boundOutput{}, nil
	}, Hooks{})

	server := serve(t, nil, func(*http.Request) *Request { return nil }, binding)
	status, _, body := send(t, http.MethodPost, server.URL+"/api/v2/bound", nil)
	if status != http.StatusInternalServerError || called {
		t.Errorf("a request with no request value answered %d (handler called %t): %s, want 500 before the handler", status, called, body)
	}
}

func TestTheCallersResolveOnceWhenFirstAsked(t *testing.T) {
	t.Parallel()
	optionalCalls, personCalls := 0, 0
	refusal := errors.New("no person acts here")
	callers := NewCallers(
		func() (any, bool, error) { optionalCalls++; return "ada", true, nil },
		func(supplied any) (any, error) { return supplied, nil },
		func() (any, error) { personCalls++; return nil, refusal },
	)
	if optionalCalls != 0 || personCalls != 0 {
		t.Fatalf("making the callers resolved %d optional and %d person callers, want none before a handler asks", optionalCalls, personCalls)
	}
	for range 3 {
		if caller, present, err := callers.Optional(); caller != "ada" || !present || err != nil {
			t.Fatalf("Optional() = %v, %t, %v, want ada", caller, present, err)
		}
		if _, err := callers.Person(); !errors.Is(err, refusal) {
			t.Fatalf("Person() refused with %v, want the resolver's own refusal", err)
		}
	}
	if optionalCalls != 1 || personCalls != 1 {
		t.Errorf("three asks resolved the optional caller %d times and the person %d times, want once each", optionalCalls, personCalls)
	}
	if supplied, err := callers.From("grace"); supplied != "grace" || err != nil {
		t.Errorf("From(grace) = %v, %v, want the supplied actor checked", supplied, err)
	}
}

type rawOperationInput = In[struct{}, struct{}]

func TestARawAnswerIsWrittenAsItsBytes(t *testing.T) {
	t.Parallel()
	op := Operation[rawOperationInput, Raw]{Huma: huma.Operation{Method: http.MethodGet, Path: "/raw"}}
	binding := Bind(op, func(context.Context, *rawOperationInput) (*Raw, error) {
		return &Raw{Status: http.StatusOK, ContentType: "text/plain; charset=utf-8", ContentDisposition: `attachment; filename="a.txt"`, Body: []byte("a & b\n")}, nil
	}, Hooks{})

	server := serve(t, nil, func(*http.Request) *Request { return &Request{Version: 2} }, binding)
	status, header, body := send(t, http.MethodGet, server.URL+"/api/v2/raw", nil)
	if status != http.StatusOK || string(body) != "a & b\n" || header.Get("Content-Type") != "text/plain; charset=utf-8" ||
		header.Get("Content-Disposition") != `attachment; filename="a.txt"` || header.Get("ETag") != "" {
		t.Errorf("the raw answer is %d %v: %q, want 200 text/plain with its disposition, no ETag, and its bytes", status, header, body)
	}
}

type flushRecorder struct {
	*httptest.ResponseRecorder
	frames []string
}

func (recorder *flushRecorder) Flush() {
	recorder.frames = append(recorder.frames, recorder.Body.String())
}

func TestAStreamWritesAndFlushesEachFrame(t *testing.T) {
	t.Parallel()
	op := Operation[rawOperationInput, Stream]{Huma: huma.Operation{Method: http.MethodGet, Path: "/stream"}}
	binding := Bind(op, func(context.Context, *rawOperationInput) (*Stream, error) {
		return &Stream{Body: func(ctx huma.Context) {
			ctx.SetHeader("Content-Type", "text/event-stream")
			ctx.SetStatus(http.StatusOK)
			for _, frame := range []string{"data: one\n\n", "data: two\n\n"} {
				io.WriteString(ctx.BodyWriter(), frame)
				ctx.BodyWriter().(http.Flusher).Flush()
			}
		}}, nil
	}, Hooks{})

	mux := compose(t, nil, func(*http.Request) *Request { return &Request{Version: 2} }, binding)
	recorder := &flushRecorder{ResponseRecorder: httptest.NewRecorder()}
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v2/stream", nil))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatalf("the stream answered %d %q, want 200 text/event-stream", recorder.Code, recorder.Header().Get("Content-Type"))
	}
	if want := []string{"data: one\n\n", "data: one\n\ndata: two\n\n"}; fmt.Sprint(recorder.frames) != fmt.Sprint(want) {
		t.Errorf("the flushes held %q, want one flush after each frame: %q", recorder.frames, want)
	}
}

func TestACallSendsItsRequestAndDecodesTheAnswer(t *testing.T) {
	t.Parallel()
	op := boundOperation("/bound/{id}")
	var seen *http.Request
	var sentBody []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		sentBody, _ = io.ReadAll(r.Body)
		switch r.URL.Query().Get("state") {
		case "refused":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusConflict)
			io.WriteString(w, `{"code":"ISSUE_CLAIMED","error":"the issue is claimed"}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("ETag", `"v2"`)
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"title":"t","id":"ISS 1"}`)
		}
	}))
	t.Cleanup(server.Close)

	answer, err := op.Call(context.Background(), server.Client(), server.URL, []string{"ISS 1"}, boundQuery{Limit: 2, State: "open"}, boundBody{Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if seen.Method != http.MethodPost || seen.URL.EscapedPath() != "/api/v2/bound/ISS%201" || seen.URL.RawQuery != "limit=2&state=open" ||
		strings.TrimSpace(string(sentBody)) != `{"title":"t"}` || seen.Header.Get("Content-Type") != "application/json" {
		t.Errorf("the call sent %s %s?%s %q (%s), want POST /api/v2/bound/ISS%%201?limit=2&state=open with the JSON body",
			seen.Method, seen.URL.EscapedPath(), seen.URL.RawQuery, sentBody, seen.Header.Get("Content-Type"))
	}
	if answer.Status != http.StatusCreated || answer.Output == nil || answer.Output.Status != http.StatusCreated ||
		answer.Output.Body.Title != "t" || answer.Output.Body.ID != "ISS 1" || answer.Header.Get("ETag") != `"v2"` {
		t.Errorf("the call's answer is %+v, want 201 with the decoded body", answer)
	}

	_, err = op.Call(context.Background(), server.Client(), server.URL, []string{"x"}, boundQuery{State: "refused"}, nil)
	var problem *Problem
	if !errors.As(err, &problem) || problem.GetStatus() != http.StatusConflict || problem.Code() != "ISSUE_CLAIMED" ||
		problem.Error() != "the issue is claimed" || problem.GetHeaders().Get("Retry-After") != "5" {
		t.Errorf("a refusal decoded as %v, want its problem with its status, code, message and headers", err)
	}
	if _, err := op.Call(context.Background(), server.Client(), server.URL, []string{"x"}, boundBody{}, nil); err == nil ||
		!strings.Contains(err.Error(), "POST /bound/{id}") {
		t.Errorf("a query of another type was sent with %v, want a refusal naming the operation", err)
	}
	if _, err := op.Call(context.Background(), server.Client(), server.URL, nil, boundQuery{}, nil); err == nil {
		t.Error("a call with too few path values was sent")
	}
	ended, end := context.WithCancel(t.Context())
	end()
	if _, err := op.Call(ended, server.Client(), server.URL, []string{"x"}, boundQuery{}, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a call whose context had ended gave %v, want an error that wraps the context's own", err)
	}
}

type optionalQuery struct {
	Open  *bool  `query:"open"`
	Depth *int   `query:"depth"`
	State string `query:"state"`
}

type defaultedQuery struct {
	Mentions bool `query:"mentions" default:"true"`
	Closed   bool `query:"closed" default:"false"`
	Days     int  `query:"days" default:"7" min:"1"`
}

// TestACallSendsAFalseWhoseDefaultIsTrue: the server would read a false that is left out as true.
func TestACallSendsAFalseWhoseDefaultIsTrue(t *testing.T) {
	t.Parallel()
	for query, want := range map[defaultedQuery]string{{}: "mentions=false", {Mentions: true, Closed: true, Days: 3}: "closed=true&days=3&mentions=true"} {
		if values, err := encodeQuery(query); err != nil || values.Encode() != want {
			t.Errorf("the query %+v is sent as %q, %v, want %q", query, values.Encode(), err, want)
		}
	}
}

func TestACallSendsAPointersZeroValueAndLeavesOutWhatIsNotSet(t *testing.T) {
	t.Parallel()
	op := Operation[In[optionalQuery, struct{}], struct{}]{
		Huma: huma.Operation{Method: http.MethodDelete, Path: "/bound"}, Query: optionalQuery{},
	}
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.URL.RawQuery
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	for _, test := range []struct {
		query optionalQuery
		want  string
	}{
		{optionalQuery{}, ""},
		{optionalQuery{Open: new(bool), Depth: new(int)}, "depth=0&open=false"},
	} {
		if _, err := op.Call(t.Context(), server.Client(), server.URL, nil, test.query, nil); err != nil || sent != test.want {
			t.Errorf("the call sent the query %q, %v, want %q", sent, err, test.want)
		}
	}
}

func TestAnAnswerThatHasNoBodyDecodesToTheEmptyBody(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusNoContent, http.StatusNotModified} {
		answer, err := boundOperation("/bound").Decode(status, http.Header{"Etag": {`"v2"`}}, nil)
		if err != nil || answer.Output == nil || answer.Output.Status != status || answer.Header.Get("ETag") != `"v2"` {
			t.Errorf("an answer %d of an operation with a JSON body decoded as %+v, %v, want its status and headers", status, answer, err)
		}
	}
}

// TestAProblemAtASuccessStatusIsARefusal: a repeat whose first answer is not kept is answered a problem with the
// first answer's status.
func TestAProblemAtASuccessStatusIsARefusal(t *testing.T) {
	t.Parallel()
	_, err := boundOperation("/bound").Decode(http.StatusCreated, http.Header{"Content-Type": {"application/problem+json"}},
		[]byte(`{"type":"about:blank","title":"Answer Not Kept","status":201,"detail":"it is not kept","code":"ANSWER_NOT_KEPT","error":"it is not kept"}`))
	problem, refused := errors.AsType[*Problem](err)
	if !refused || problem.Code() != "ANSWER_NOT_KEPT" || problem.GetStatus() != http.StatusCreated || problem.Error() != "it is not kept" {
		t.Errorf("the answer decoded with %v, want the refusal ANSWER_NOT_KEPT at 201", err)
	}
}

func TestACallSendsAnUploadAsItsFileAndItsFields(t *testing.T) {
	t.Parallel()
	type fields struct {
		Title  string   `json:"title"`
		Labels []string `json:"labels"`
		Width  int      `json:"width"`
		Parent *string  `json:"parent"`
	}
	op := Operation[In[struct{}, fields], struct{}]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/files"}, Body: RequestBody{Kind: BodyUpload, Type: fields{}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1024); err != nil {
			t.Errorf("the call sent no form: %v", err)
			return
		}
		want := map[string][]string{"title": {`the "first" & last`}, "labels": {`["a","b"]`}, "width": {"3"}}
		if fmt.Sprint(r.MultipartForm.Value) != fmt.Sprint(want) {
			t.Errorf("the call sent the fields %q, want %q", r.MultipartForm.Value, want)
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			t.Errorf("the call sent no file: %v", err)
			return
		}
		content, err := io.ReadAll(file)
		if err != nil || header.Filename != "paint.png" || header.Header.Get("Content-Type") != "image/png" || string(content) != "\x00\xffred" {
			t.Errorf("the call sent the file %q of %q: %q, %v, want the upload's own", header.Filename, header.Header.Get("Content-Type"), content, err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	_, err := op.Call(t.Context(), server.Client(), server.URL, nil, nil, Upload{
		Fields: fields{Title: `the "first" & last`, Labels: []string{"a", "b"}, Width: 3},
		File:   UploadFile{Name: "paint.png", ContentType: "image/png", Content: []byte("\x00\xffred")},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestACallPassesOverAMemberThatADecodeRefuses answers with a member that no type of the operation
// states, as a newer server does to a client already shipped: the call gives the rest of the answer,
// or of the refusal, and the strict decode of the same answer names the member.
func TestACallPassesOverAMemberThatADecodeRefuses(t *testing.T) {
	t.Parallel()
	op := boundOperation("/bound/{id}")
	answers := map[string]string{
		"at the top": `{"title":"t","extra":1}`,
		"nested":     `{"title":"t","query":{"Limit":2,"extra":1}}`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if answer, held := answers[r.URL.Query().Get("state")]; held {
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, answer)
			return
		}
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"code":"ISSUE_CLAIMED","error":"the issue is claimed","extra":{"deep":1}}`)
	}))
	t.Cleanup(server.Close)

	for where, body := range answers {
		answer, err := op.Call(t.Context(), server.Client(), server.URL, []string{"x"}, boundQuery{State: where}, nil)
		if err != nil || answer.Output.Body.Title != "t" {
			t.Errorf("a call answered with an unknown member %s gave %+v, %v, want the rest of the answer", where, answer, err)
		}
		if _, err := op.Decode(http.StatusCreated, answer.Header, []byte(body)); err == nil || !strings.Contains(err.Error(), `"extra"`) {
			t.Errorf("the decode of an unknown member %s gave %v, want a refusal naming it", where, err)
		}
	}
	_, err := op.Call(t.Context(), server.Client(), server.URL, []string{"x"}, boundQuery{State: "refused"}, nil)
	var problem *Problem
	if !errors.As(err, &problem) || problem.Code() != "ISSUE_CLAIMED" || problem.Error() != "the issue is claimed" {
		t.Errorf("a call refused with an unknown member gave %v, want the refusal", err)
	}
}

// TestAWritesRecipientsDecodeApartFromItsAnswer decodes the member that the server adds to a write's
// answer, which no output type states: a write gives it beside its body, and a read refuses it.
func TestAWritesRecipientsDecodeApartFromItsAnswer(t *testing.T) {
	t.Parallel()
	header := http.Header{"Content-Type": {"application/json"}}
	write := boundOperation("/bound/{id}")
	answer, err := write.Decode(http.StatusCreated, header, []byte(`{"title":"a & b","id":"ISS 1","write_recipients":{"known":true,"items":[]}}`))
	if err != nil || answer.Output.Body.Title != "a & b" || answer.Output.Body.ID != "ISS 1" || string(answer.WriteRecipients) != `{"known":true,"items":[]}` {
		t.Errorf("the write's answer decoded as %+v, %v, want its body and its recipients", answer, err)
	}
	if answer, err := write.Decode(http.StatusCreated, header, []byte(`{"title":"t"}`)); err != nil || answer.WriteRecipients != nil {
		t.Errorf("a write's answer with no recipients decoded as %+v, %v, want none", answer, err)
	}
	read := write
	read.Huma.Method = http.MethodGet
	if _, err := read.Decode(http.StatusOK, header, []byte(`{"title":"t","write_recipients":{}}`)); err == nil || !strings.Contains(err.Error(), "write_recipients") {
		t.Errorf("a read's answer with recipients decoded with %v, want a refusal naming the member", err)
	}
}

func TestADecodedRawAnswerKeepsItsBytes(t *testing.T) {
	t.Parallel()
	op := Operation[rawOperationInput, Raw]{Huma: huma.Operation{Method: http.MethodGet, Path: "/raw"}}
	answer, err := op.Decode(http.StatusOK, http.Header{"Content-Type": {"text/plain"}}, []byte("a & b"))
	if err != nil || answer.Output == nil || !bytes.Equal(answer.Output.Body, []byte("a & b")) || answer.Output.ContentType != "text/plain" {
		t.Errorf("Decode of a raw answer gave %+v, %v, want its bytes and content type", answer, err)
	}
}

func TestExplicitDocumentBodiesDoNotMakeHumaReadDecodedInput(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		for _, generated := range []bool{false, true} {
			t.Run(fmt.Sprintf("v%d/generated=%t", version, generated), func(t *testing.T) {
				op := boundOperation("/explicit")
				op.Huma.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{
					"application/json": {Schema: &huma.Schema{Type: huma.TypeObject, Required: []string{"title"},
						Properties: map[string]*huma.Schema{"title": {Type: huma.TypeString}}}},
					"multipart/form-data": {Schema: &huma.Schema{Type: huma.TypeObject, Required: []string{"file"},
						Properties: map[string]*huma.Schema{"file": {Type: huma.TypeString, Format: "binary"}}}},
				}}
				op.Body = RequestBody{Kind: BodyUpload, Type: boundBody{}}
				calls := 0
				var body boundBody
				var raw, media string
				var file UploadFile
				var binding Binding
				if generated {
					binding = BindHandler(Generated(op), func(w http.ResponseWriter, r *http.Request) {
						calls++
						request, ok := RequestOf(r.Context())
						if !ok {
							t.Fatal("the generated handler has no decoded request")
						}
						body, raw, media = request.Body.(boundBody), string(request.Raw), request.MediaType
						file = UploadFile{}
						if request.File != nil {
							file = *request.File
						}
						w.WriteHeader(http.StatusCreated)
					}, Hooks{})
				} else {
					binding = Bind(op, func(_ context.Context, in *boundInput) (*boundOutput, error) {
						calls++
						body, raw, media, file = in.Body(), string(in.Raw()), in.MediaType(), in.File()
						return &boundOutput{Status: http.StatusCreated}, nil
					}, Hooks{})
				}
				var decoded *Request
				mux := compose(t, func(facts OperationFacts) func(http.Handler) http.Handler {
					stated := facts.Huma.RequestBody
					if stated == nil || !stated.Required || len(stated.Content) != 2 ||
						stated.Content["application/json"].Schema == nil || stated.Content["multipart/form-data"].Schema == nil {
						t.Fatal("the layer lost the operation's document schemas")
					}
					return func(next http.Handler) http.Handler {
						return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							decoded = &Request{Version: version}
							if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
								if err := r.ParseMultipartForm(1024); err != nil {
									w.WriteHeader(http.StatusBadRequest)
									return
								}
								defer r.MultipartForm.RemoveAll()
								upload, header, err := r.FormFile("file")
								if err != nil {
									w.WriteHeader(http.StatusBadRequest)
									return
								}
								content, err := io.ReadAll(upload)
								_ = upload.Close()
								if err != nil {
									t.Error(err)
									w.WriteHeader(http.StatusBadRequest)
									return
								}
								decoded.Body = boundBody{Title: r.FormValue("title")}
								decoded.File = &UploadFile{Name: header.Filename, ContentType: header.Header.Get("Content-Type"), Content: content}
								decoded.MediaType = "multipart/form-data"
							} else {
								content, err := io.ReadAll(r.Body)
								var value boundBody
								if err != nil || json.Unmarshal(content, &value) != nil {
									w.WriteHeader(http.StatusBadRequest)
									return
								}
								decoded.Body, decoded.Raw, decoded.MediaType = value, content, "application/json"
								r.Body = io.NopCloser(bytes.NewReader(content))
							}
							next.ServeHTTP(w, r)
						})
					}
				}, func(*http.Request) *Request { return decoded }, binding)
				var form bytes.Buffer
				writer := multipart.NewWriter(&form)
				if err := writer.WriteField("title", "paint"); err != nil {
					t.Fatal(err)
				}
				part, err := writer.CreateFormFile("file", "paint.bin")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := part.Write([]byte("\x00\xffred")); err != nil {
					t.Fatal(err)
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				for _, sent := range []struct {
					name, media, body, title string
					status                   int
				}{
					{"JSON", "application/json", `{"title":"paint"}`, "paint", http.StatusCreated},
					{"JSON missing a document-required member", "application/json", `{}`, "", http.StatusCreated},
					{"multipart", writer.FormDataContentType(), form.String(), "paint", http.StatusCreated},
					{"malformed JSON", "application/json", `{"title"`, "", http.StatusBadRequest},
					{"malformed multipart", writer.FormDataContentType(), "--broken\r\n", "", http.StatusBadRequest},
				} {
					before := calls
					request := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v%d/explicit", version), strings.NewReader(sent.body))
					request.Header.Set("Content-Type", sent.media)
					answer := httptest.NewRecorder()
					mux.ServeHTTP(answer, request)
					wantCalls := 1
					if sent.status == http.StatusBadRequest {
						wantCalls = 0
					}
					if answer.Code != sent.status || calls != before+wantCalls {
						t.Fatalf("%s answered %d %s with %d handler calls, want %d with %d calls", sent.name, answer.Code, answer.Body, calls-before, sent.status, wantCalls)
					}
					if wantCalls == 0 {
						continue
					}
					if body.Title != sent.title {
						t.Errorf("%s handler read %+v, want title %q", sent.name, body, sent.title)
					}
					if sent.media == "application/json" && (raw != sent.body || media != sent.media || file.Name != "") {
						t.Errorf("JSON input = raw %q, media %q, file %+v, want %q, application/json, no file", raw, media, file, sent.body)
					}
					if sent.name == "multipart" && (raw != "" || media != "multipart/form-data" ||
						file.Name != "paint.bin" || string(file.Content) != "\x00\xffred" || file.ContentType != "application/octet-stream") {
						t.Errorf("multipart input = raw %q, media %q, file %+v, want its name, type and original bytes", raw, media, file)
					}
				}
			})
		}
	}
}
