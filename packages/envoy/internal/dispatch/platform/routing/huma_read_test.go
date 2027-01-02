//go:build testhooks

package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type ReadFilters struct {
	Issue Optional[string] `query:"issue" allowEmptyValue:"true"`
	State string           `query:"state" enum:"open,closed"`
}

type readBody struct {
	Title string   `json:"title" required:"true" maxLength:"5"`
	Kind  string   `json:"kind" closedset:"read-test-kind"`
	Depth *int     `json:"depth" minimum:"0"`
	Tags  []string `json:"tags" maxItems:"2"`
}

func (readBody) ValidateJSONBody(body []byte) error {
	if bytes.Contains(body, []byte("barred")) {
		return apicode.Refuse(apicode.InvalidKind, "the body's own check refuses it")
	}
	return nil
}

type readInput struct {
	Chain
	ID     string `path:"id"`
	Limit  int    `query:"limit" minimum:"0" maximum:"200" default:"50"`
	Offset int    `query:"offset" minimum:"0"`
	ReadFilters
	Names   []string         `query:"name,explode"`
	Labels  []string         `query:"labels"`
	Ready   bool             `query:"ready"`
	Whole   bool             `query:"whole" default:"true"`
	Since   time.Time        `query:"since"`
	Color   string           `query:"color" closedset:"read-test-kind"`
	Sort    string           `query:"sort" enum:"name,-name" default:"-name"`
	IfMatch Optional[string] `header:"If-Match"`
	Body    *readBody
}

var readOperation = Operation[readInput, struct{}]{
	Huma:   huma.Operation{Method: http.MethodPost, Path: "/read/{id}"},
	Policy: Policy{Versions: OnlyV2, List: ListBounds{Default: 50, Max: 200, Counts: true}},
}

// keyFreed is the header of an answer that a server of serveRead keeps under no key.
const keyFreed = "X-Key-Freed"

// serveRead serves bindings as a server does: a chain that refuses a request first, reads its body, and
// answers each error with its code. Huma reads each operation, or the decoder where decoded is set, which
// serves them at /api/v1 in place of /api/v2.
func serveRead(t *testing.T, decoded bool, bindings ...Binding) http.Handler {
	t.Helper()
	ClosedSets["read-test-kind"] = []string{"a", "b"}
	withContext, plain, strict := huma.NewErrorWithContext, huma.NewError, huma.ValidateStrictCasing
	huma.NewErrorWithContext, huma.ValidateStrictCasing = ErrorOf, true
	huma.NewError = func(status int, message string, errs ...error) huma.StatusError {
		return ErrorOf(nil, status, message, errs...)
	}
	t.Cleanup(func() {
		huma.NewErrorWithContext, huma.NewError, huma.ValidateStrictCasing = withContext, plain, strict
		delete(ClosedSets, "read-test-kind")
	})
	if decoded {
		for index := range bindings {
			bindings[index].facts.Policy.Versions = OnlyV1
		}
	}
	layer := testLayer(func(OperationFacts) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Stranger") != "" {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				next.ServeHTTP(w, r)
			})
		}
	}, func(r *http.Request) *Request {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		request := &Request{PathValue: r.PathValue, Headers: r.Header, Version: 2, Raw: raw, Problem: problemOf}
		request.DropAnswer = func() { request.writer.Header().Set(keyFreed, "true") }
		if name := r.Header.Get("X-File"); name != "" {
			request.File, request.MediaType = &UploadFile{Name: name}, "multipart/form-data"
		}
		if decoded {
			request.Query = decodedQuery(t, bindings[0].Facts(), r)
			body := reflect.New(reflect.TypeOf(bindings[0].Facts().Body.Type))
			if len(raw) > 0 {
				if err := json.Unmarshal(raw, body.Interface()); err != nil {
					t.Error(err)
				}
			}
			request.Body = body.Elem().Interface()
		}
		return request
	}, nil)
	mux := http.NewServeMux()
	if err := Compose(humago.New(mux, readConfig()), layer, bindings); err != nil {
		t.Fatal(err)
	}
	return mux
}

func readConfig() huma.Config {
	config := huma.Config{
		OpenAPI:                 &huma.OpenAPI{Components: &huma.Components{Schemas: NewRegistry(nil)}},
		Formats:                 map[string]huma.Format{"application/json": {Marshal: huma.DefaultJSONFormat.Marshal, Unmarshal: ReadJSON}},
		FieldsOptionalByDefault: true, AllowAdditionalPropertiesByDefault: true,
	}
	return config
}

func problemOf(_ context.Context, _ string, err error) *Problem {
	type answer struct {
		Code  string `json:"code"`
		Error string `json:"error"`
		Input string `json:"input"`
	}
	if made, ok := errors.AsType[*Problem](err); ok {
		return made
	}
	if unknown, ok := errors.AsType[*QueryKeyUnknownError](err); ok {
		return NewProblem(http.StatusBadRequest, "QUERY_KEY_UNKNOWN", err.Error(), answer{Code: "QUERY_KEY_UNKNOWN", Error: err.Error(), Input: unknown.Key}, nil)
	}
	if refused, ok := errors.AsType[*apicode.Refused](err); ok {
		return NewProblem(refused.Code.Status(), refused.Code.Name(), err.Error(), answer{Code: refused.Code.Name(), Error: err.Error(), Input: refused.Input}, nil)
	}
	return NewProblem(http.StatusInternalServerError, "INTERNAL", err.Error(), answer{Code: "INTERNAL", Error: err.Error()}, nil)
}

func sendRead(handler http.Handler, target, body string, header http.Header) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	for name, values := range header {
		request.Header[name] = values
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	return answer
}

func TestAHandlerReadsTheSameInputWhoeverReadTheRequest(t *testing.T) {
	type heard struct {
		readInput
		raw     string
		members int
		address string
	}
	requests := []struct {
		name, target, body string
		header             http.Header
		want               func(*readInput)
	}{
		{"a full request", "/read/r%201?limit=3&offset=4&issue=ISS-1&state=open&name=a&name=b,c&labels=x,y&ready=true&since=2026-01-02T03:04:05Z&color=b&sort=name&session=s",
			`{"title":"a & b","kind":"a","depth":2,"tags":["t"],"unstated":1}`, http.Header{"If-Match": {`"v1"`}}, func(in *readInput) {
				in.ID, in.Limit, in.Offset, in.State, in.Sort = "r 1", 3, 4, "open", "name"
				in.Issue, in.IfMatch = Optional[string]{Value: "ISS-1", Set: true}, Optional[string]{Value: `"v1"`, Set: true}
				in.Names, in.Labels, in.Ready, in.Color = []string{"a", "b,c"}, []string{"x", "y"}, true, "b"
				in.Since = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
				in.Body = &readBody{Title: "a & b", Kind: "a", Depth: new(2), Tags: []string{"t"}}
			}},
		{"nothing but the path", "/read/1", "", nil, func(*readInput) {}},
		{"a session with no value", "/read/1?session=", "", nil, func(*readInput) {}},
		{"no rows", "/read/1?limit=0", "", nil, func(in *readInput) { in.Limit = 0 }},
		{"a 0 and a false beside a body, where the keys have a default", "/read/1?limit=0&whole=false", `{"title":"t"}`, nil, func(in *readInput) {
			in.Limit, in.Whole, in.Body = 0, false, &readBody{Title: "t"}
		}},
		{"a key that is given with no value", "/read/1?issue=", "", nil, func(in *readInput) { in.Issue.Set = true }},
		{"a list given twice where its commas split it", "/read/1?labels=a,b&labels=c", "", nil, func(in *readInput) { in.Labels = []string{"a", "b", "c"} }},
		{"a list that ends in a comma", "/read/1?labels=a,", "", nil, func(in *readInput) { in.Labels = []string{"a", ""} }},
		{"that list as the address of a next page gives it", "/read/1?labels=a&labels=", "", nil, func(in *readInput) { in.Labels = []string{"a", ""} }},
		{"a key that is written with an escape", "/read/1?lim%69t=7", "", nil, func(in *readInput) { in.Limit = 7 }},
		{"half of a surrogate pair", "/read/1", `{"title":"\ud800b"}`, nil, func(in *readInput) { in.Body = &readBody{Title: "\ufffdb"} }},
		{"a byte that is not UTF-8", "/read/1", "{\"title\":\"\xffb\"}", nil, func(in *readInput) { in.Body = &readBody{Title: "\ufffdb"} }},
		{"a member that is null", "/read/1", `{"title":"t","depth":null}`, nil, func(in *readInput) { in.Body = &readBody{Title: "t"} }},
	}
	for reader, root := range map[string]string{"Huma": "/api/v2", "the decoder": "/api/v1"} {
		var got *heard
		handler := serveRead(t, root == "/api/v1", Bind(readOperation, func(_ context.Context, in *readInput) (*struct{}, error) {
			got = &heard{readInput: *in, raw: string(in.Raw()), members: len(in.Members()), address: in.Address().RequestURI()}
			got.Chain = Chain{}
			return &struct{}{}, nil
		}, Hooks{}))
		for _, test := range requests {
			t.Run(reader+" reads "+test.name, func(t *testing.T) {
				got = nil
				target := root + test.target
				answer := sendRead(handler, target, test.body, test.header)
				if answer.Code != http.StatusNoContent || got == nil {
					t.Fatalf("answered %d %s, want 204 from the handler", answer.Code, answer.Body)
				}
				want := readInput{ID: "1", Limit: 50, Sort: "-name", Whole: true}
				test.want(&want)
				if !reflect.DeepEqual(got.readInput, want) {
					t.Errorf("the handler read\n%+v\nwant\n%+v", got.readInput, want)
				}
				if members := strings.Count(test.body, `":`); got.raw != test.body || got.members != members || got.address != target {
					t.Errorf("the handler read the body %q of %d members at %s, want %q of %d at %s", got.raw, got.members, got.address, test.body, members, target)
				}
			})
		}
	}
}

func TestHumasReadRefusesWhatItWouldPassOver(t *testing.T) {
	handled := 0
	type neededInput struct {
		Issue   string   `query:"issue" required:"true"`
		Include []string `query:"include" enum:"body,links"`
		Body    readBody
	}
	type pointedInput struct {
		Body *readBody `required:"true"`
	}
	pointed := Operation[pointedInput, struct{}]{Huma: huma.Operation{Method: http.MethodPost, Path: "/pointed"}, Policy: Policy{Versions: OnlyV2}}
	if pointed.Facts().Body.Optional {
		t.Error("the document says that the body of /pointed may be left out")
	}
	handler := serveRead(t, false, Bind(readOperation, func(context.Context, *readInput) (*struct{}, error) {
		handled++
		return &struct{}{}, nil
	}, Hooks{}), Bind(Operation[neededInput, struct{}]{Huma: huma.Operation{Method: http.MethodPost, Path: "/needed"}, Policy: Policy{Versions: OnlyV2}}, func(context.Context, *neededInput) (*struct{}, error) {
		handled++
		return &struct{}{}, nil
	}, Hooks{}), Bind(pointed, func(context.Context, *pointedInput) (*struct{}, error) {
		handled++
		return &struct{}{}, nil
	}, Hooks{}))
	const at, needed, invalid, unknown, capped = "/api/v2/read/1", "/api/v2/needed", "INVALID_INPUT", "QUERY_KEY_UNKNOWN", "CAP_EXCEEDED"
	for _, test := range []struct{ name, target, body, code, input string }{
		{"a key that it does not declare", at + "?unstated=1", "", unknown, "unstated"},
		{"two such keys, of which the first by name is named", at + "?z=1&b=2", "", unknown, "b"},
		{"a key given twice", at + "?limit=3&limit=4", "", invalid, "limit"},
		{"two sessions", at + "?session=a&session=b", "", invalid, "session"},
		{"a limit with no value", at + "?limit=", "", invalid, "limit"},
		{"a filter with no value", at + "?state=", "", invalid, "state"},
		{"a key with no equals sign", at + "?ready", "", invalid, "ready"},
		{"1 for true", at + "?ready=1", "", invalid, "ready"},
		{"a query that cannot be read", at + "?state=%zz", "", invalid, ""},
		{"a query with a NUL", at + "?name=a%00", "", invalid, "name"},
		{"a query that is not UTF-8", at + "?name=%ff", "", invalid, "name"},
		{"a path with a NUL", "/api/v2/read/a%00", "", invalid, "id"},
		{"a limit over the list's", at + "?limit=201", "", invalid, "limit"},
		{"a limit that is no number", at + "?limit=x", "", invalid, "limit"},
		{"a value that its enum does not list", at + "?state=ajar", "", invalid, "state"},
		{"a value that its closed set does not hold", at + "?color=c", "", invalid, "color"},
		{"a time that is none", at + "?since=noon", "", invalid, "since"},
		{"a time with no offset", at + "?since=2026-12-31T10:00:00", "", invalid, "since"},
		{"a time whose plus is a space", at + "?since=2026-12-31T10:00:00+01:00", "", invalid, "since"},
		{"a fraction for a limit", at + "?limit=1.5", "", invalid, "limit"},
		{"a limit of more digits than an integer has", at + "?limit=99999999999999999999", "", invalid, "limit"},
		{"a list with an empty value", at + "?name=a&name=", "", invalid, "name"},
		{"two pairs with a semicolon between them", at + "?state=open;limit=3", "", invalid, ""},
		{"no JSON", at, `{"title"`, invalid, ""},
		{"a member given twice", at, `{"title":"t","title":"u"}`, invalid, ""},
		{"a member with a NUL", at, `{"title":"\u0000"}`, invalid, ""},
		{"no member that it needs", at, `{"kind":"a"}`, invalid, ""},
		{"a member's name in another case", at, `{"Title":"t"}`, invalid, ""},
		{"a member of another type", at, `{"title":"t","depth":"deep"}`, invalid, "depth"},
		{"a member that its closed set does not hold", at, `{"title":"t","kind":"c"}`, invalid, "kind"},
		{"a text over its length", at, `{"title":"titles"}`, capped, "title"},
		{"a list over its length", at, `{"title":"t","tags":["1","2","3"]}`, capped, "tags"},
		{"the body's own check", at, `{"title":"t","tags":["barred"]}`, "INVALID_KIND", ""},
		{"no key that it needs", needed, `{"title":"t"}`, invalid, "issue"},
		{"a list with a value that its enum does not list", needed + "?issue=A&include=body,text", `{"title":"t"}`, invalid, "include"},
		{"no body where it needs one", needed + "?issue=A", "", invalid, ""},
		{"no body where a pointer says that it needs one", "/api/v2/pointed", "", invalid, ""},
		{"two faults, of which the query's is the first", at + "?limit=x", `{}`, invalid, "limit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			answer := sendRead(handler, test.target, test.body, nil)
			var refusal struct{ Code, Error, Input string }
			if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("answered %d %s: %v", answer.Code, answer.Body, err)
			}
			if answer.Code != http.StatusBadRequest || refusal.Code != test.code || refusal.Input != test.input || refusal.Error == "" {
				t.Errorf("answered %d %+v, want 400 %s of the input %q", answer.Code, refusal, test.code, test.input)
			}
		})
	}
	if handled != 0 {
		t.Errorf("the handler ran for %d refused requests, want none", handled)
	}
	if answer := sendRead(handler, at+"?unstated=1", `{`, http.Header{"X-Stranger": {"1"}}); answer.Code != http.StatusUnauthorized {
		t.Errorf("a stranger's faulty request answered %d, want the chain's 401 before Huma reads", answer.Code)
	}
}

// TestHumaReadsAFormsFieldsAndTheChainGivesItsFile sends what the chain makes of a form, its fields as JSON:
// Huma holds them to the body's type as it holds a JSON body, and the handler gets the file beside them.
func TestHumaReadsAFormsFieldsAndTheChainGivesItsFile(t *testing.T) {
	type input struct {
		Chain
		Body readBody
		File UploadFile
	}
	var got *input
	handler := serveRead(t, false, Bind(Operation[input, struct{}]{Huma: huma.Operation{Method: http.MethodPost, Path: "/uploaded"}, Policy: Policy{Versions: OnlyV2}},
		func(_ context.Context, in *input) (*struct{}, error) { got = in; return &struct{}{}, nil }, Hooks{}))
	for _, test := range []struct {
		name, body, refusal string
		header              http.Header
		file, media         string
	}{
		{"a form", `{"title":"t","depth":2}`, "", http.Header{"Content-Type": {"multipart/form-data; boundary=b"}, "X-File": {"notes.txt"}}, "notes.txt", "multipart/form-data"},
		{"JSON", `{"title":"t","depth":2}`, "", http.Header{"Content-Type": {"application/json"}}, "", ""},
		{"a form without a field that its type needs", `{"depth":2}`, `"INVALID_INPUT"`, http.Header{"Content-Type": {"multipart/form-data; boundary=b"}, "X-File": {"notes.txt"}}, "", ""},
		{"a form with a field over its length", `{"title":"titles"}`, `"CAP_EXCEEDED"`, http.Header{"Content-Type": {"multipart/form-data; boundary=b"}, "X-File": {"notes.txt"}}, "", ""},
	} {
		got = nil
		answer := sendRead(handler, "/api/v2/uploaded", test.body, test.header)
		if test.refusal != "" {
			if answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), test.refusal) || got != nil {
				t.Errorf("%s answered %d %s, want 400 %s before the handler", test.name, answer.Code, answer.Body, test.refusal)
			}
			continue
		}
		if answer.Code != http.StatusNoContent || got == nil {
			t.Errorf("%s answered %d %s, want 204 from the handler", test.name, answer.Code, answer.Body)
			continue
		}
		if want := (readBody{Title: "t", Depth: new(2)}); !reflect.DeepEqual(got.Body, want) || got.File.Name != test.file || got.MediaType() != test.media {
			t.Errorf("of %s the handler read %+v, the file %q and the type %q, want %+v, %q and %q", test.name, got.Body, got.File.Name, got.MediaType(), want, test.file, test.media)
		}
	}
}

func TestTheDecoderTakesAnEmptyValueUnlessItsKeyRefusesOne(t *testing.T) {
	type query struct {
		Issue Optional[string] `query:"issue"`
		Types []string         `query:"types,comma" allowEmptyValue:"false"`
		State string           `query:"state" allowEmptyValue:"false"`
	}
	schema, err := CompileQuery(reflect.TypeFor[query]())
	if err != nil {
		t.Fatal(err)
	}
	for name, refuses := range map[string]bool{"issue": false, "types": true, "state": true} {
		field, _ := schema.Field(name)
		_, refusal := field.Decode([]string{""}, true, reflect.New(schema.Type).Elem().FieldByIndex(field.Index), ListBounds{})
		if (refusal != nil) != refuses || refuses && (refusal.Code != apicode.InvalidQuery || !strings.Contains(refusal.Message, name)) {
			t.Errorf("%s= answered %+v, want it refused: %t", name, refusal, refuses)
		}
	}
}

func TestAHandlersOwnRefusalIsNoFaultOfTheRead(t *testing.T) {
	handler := serveRead(t, false, Bind(readOperation, func(context.Context, *readInput) (*struct{}, error) {
		return nil, apicode.Refuse(apicode.InvalidKind, "expected length <= 3 of the handler")
	}, Hooks{}))
	if answer := sendRead(handler, "/api/v2/read/1", "", nil); !strings.Contains(answer.Body.String(), `"INVALID_KIND"`) {
		t.Errorf("answered %d %s, want the handler's own code", answer.Code, answer.Body)
	}
}

type RefusedKeys struct {
	Near string `query:"near"`
}

func (keys *RefusedKeys) Resolve(huma.Context) []error {
	if keys.Near != "" {
		return []error{huma.Error400BadRequest("Huma made this")}
	}
	return nil
}

type refusedBody struct {
	Title string `json:"title"`
}

func (refusedBody) ValidateJSONBody(body []byte) error {
	if bytes.Contains(body, []byte("ready")) {
		return NewProblem(http.StatusConflict, "HELD", "held", map[string]string{"code": "HELD"}, nil)
	}
	return huma.Error400BadRequest("Huma made this")
}

// TestARefusalBeforeTheHandlerFreesItsKey: no answer stays under the key of a request that is refused
// before its handler, whoever made the refusal. One that Huma's constructor made has no code of the API,
// so it is the server's fault.
func TestARefusalBeforeTheHandlerFreesItsKey(t *testing.T) {
	type input struct {
		Chain
		RefusedKeys
		Body refusedBody
	}
	handler := serveRead(t, false, Bind(Operation[input, struct{}]{Huma: huma.Operation{Method: http.MethodPost, Path: "/refused"}, Policy: Policy{Versions: OnlyV2}},
		func(context.Context, *input) (*struct{}, error) {
			t.Error("the handler of a refused request ran")
			return nil, nil
		}, Hooks{}))
	for _, refused := range []struct {
		why, target, body, want string
		status                  int
	}{
		{"its body's check refuses it with a ready refusal", "/api/v2/refused", `{"title":"ready"}`, `"HELD"`, http.StatusConflict},
		{"its body's check refuses it with an error that Huma made", "/api/v2/refused", `{"title":"a"}`, `"INTERNAL"`, http.StatusInternalServerError},
		{"a Resolve refuses it with an error that Huma made", "/api/v2/refused?near=1", `{"title":"a"}`, `"INTERNAL"`, http.StatusInternalServerError},
	} {
		answer := sendRead(handler, refused.target, refused.body, nil)
		if answer.Code != refused.status || !strings.Contains(answer.Body.String(), refused.want) || answer.Header().Get(keyFreed) == "" {
			t.Errorf("%s: answered %d %s, its key freed %t, want %d %s with the key freed", refused.why, answer.Code, answer.Body, answer.Header().Get(keyFreed) != "", refused.status, refused.want)
		}
	}
}

// TestAHandlerChecksTheBodyThatItsOperationLeavesToIt: a program that reads the code of a refusal gets the
// handler's, where Huma's check would answer first with its own.
func TestAHandlerChecksTheBodyThatItsOperationLeavesToIt(t *testing.T) {
	for left, want := range map[bool]string{false: apicode.InvalidInput.Name(), true: apicode.InvalidKind.Name()} {
		operation := readOperation
		operation.Huma.SkipValidateBody = left
		handler := serveRead(t, false, Bind(operation, func(_ context.Context, in *readInput) (*struct{}, error) {
			if in.Body.Depth != nil && *in.Body.Depth < 0 {
				return nil, apicode.Refuse(apicode.InvalidKind, "the handler refuses it")
			}
			return &struct{}{}, nil
		}, Hooks{}))
		if answer := sendRead(handler, "/api/v2/read/r1", `{"title":"a","depth":-1}`, nil); answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), `"`+want+`"`) {
			t.Errorf("SkipValidateBody %t: a body whose depth is below its minimum answered %d %s, want 400 %s", left, answer.Code, answer.Body, want)
		}
	}
}

type ExclusiveFilters struct {
	A string `query:"a"`
	B string `query:"b"`
}

func (filters *ExclusiveFilters) Resolve(huma.Context) []error {
	if filters.A != "" && filters.B != "" {
		return []error{apicode.RefuseInput("b", apicode.InvalidKind, "a and b exclude each other")}
	}
	return nil
}

type OwnerKeys struct {
	Project string `query:"project"`
}

func (keys *OwnerKeys) Resolve(ctx huma.Context) []error {
	request, ok := RequestOf(ctx.Context())
	if !ok || keys.Project != "" && request.Version != 2 {
		return []error{errors.New("no request")}
	}
	if keys.Project == "gone" {
		return []error{apicode.Refuse(apicode.ProjectNotFound, "no such project")}
	}
	return nil
}

func TestEachResolveOfAnInputRuns(t *testing.T) {
	type input struct {
		Chain
		ExclusiveFilters
		OwnerKeys
	}
	var seen input
	handler := serveRead(t, false, Bind(Operation[input, struct{}]{Huma: huma.Operation{Method: http.MethodPost, Path: "/resolved"}, Policy: Policy{Versions: OnlyV2}},
		func(_ context.Context, in *input) (*struct{}, error) { seen = *in; return &struct{}{}, nil }, Hooks{}))
	for target, want := range map[string]string{
		"/api/v2/resolved?a=1&b=2": "INVALID_KIND", "/api/v2/resolved?project=gone": apicode.ProjectNotFound.Name(),
	} {
		if answer := sendRead(handler, target, "", nil); !strings.Contains(answer.Body.String(), `"`+want+`"`) {
			t.Errorf("%s answered %d %s, want the refusal of its Resolve, %s", target, answer.Code, answer.Body, want)
		}
	}
	if answer := sendRead(handler, "/api/v2/resolved?a=1&project=p", "", nil); answer.Code != http.StatusNoContent || seen.A != "1" || seen.Project != "p" || seen.Version() != 2 {
		t.Errorf("answered %d %s and the handler read %+v, want its input and its chain", answer.Code, answer.Body, seen)
	}
}

type coveringInput struct {
	Chain
	ExclusiveFilters
}

func (*coveringInput) Resolve(huma.Context) []error { return nil }

type EmbeddedFilters struct{ ExclusiveFilters }

type promotedInput struct {
	OwnerKeys
	EmbeddedFilters
}

type embedded struct {
	A string `query:"a"`
}

func TestAnInputThatNoReaderCouldReadWholeIsRefused(t *testing.T) {
	type query struct {
		A string `query:"a"`
	}
	refusal := func(declare func()) (said string) {
		defer func() { said, _ = recover().(string) }()
		declare()
		return ""
	}
	for name, test := range map[string]struct{ said, want string }{
		"a Resolve of its own over an embedded one":   {refusal(declares[coveringInput]("/a")), "ExclusiveFilters"},
		"an embedded Resolve over a deeper one":       {refusal(declares[promotedInput]("/a")), "ExclusiveFilters"},
		"an embedded struct with no exported name":    {refusal(declares[struct{ embedded }]("/a")), "not exported"},
		"parameters in a struct that is not embedded": {refusal(declares[struct{ Query query }]("/a")), "embedded struct alone"},
		"the key session": {refusal(declares[struct {
			Session string `query:"session"`
		}]("/a")), "session"},
		"one key twice": {refusal(declares[struct {
			A string `query:"a"`
			ExportedA
		}]("/a")), `"a" twice`},
		"the decoder's own word for a comma list": {refusal(declares[struct {
			A []string `query:"a,comma"`
		}]("/a")), `"comma"`},
		"a path value that the path does not hold": {refusal(declares[struct {
			ID string `path:"id"`
		}]("/a")), "does not hold"},
		"a path value that no field reads": {refusal(declares[struct{}]("/a/{id}")), "{id}"},
		"a sort in one direction": {refusal(declares[struct {
			Sort string `query:"sort" enum:"name,-name,made" default:"name"`
		}]("/a")), "both directions"},
		"a path value that can be absent": {refusal(declares[struct {
			ID Optional[string] `path:"id"`
		}]("/a/{id}")), "no routing.Optional"},
		"a header with a default": {refusal(declares[struct {
			Depth string `header:"Depth" default:"1"`
		}]("/a")), "a key of the query alone"},
		"a default of a key that can have no value": {refusal(declares[struct {
			A string `query:"a" default:"b" allowEmptyValue:"true"`
		}]("/a")), "allowEmptyValue"},
		"a default of the body": {refusal(declares[struct {
			Body *boundBody `default:"{}"`
		}]("/a")), "is a pointer"},
		"a member of the body with a default": {refusal(declares[struct {
			Body *struct {
				Rows []struct {
					Notify bool `json:"notify" default:"true"`
				} `json:"rows"`
			}
		}]("/a")), "Notify"},
		"a raw body":         {refusal(declares[struct{ RawBody []byte }]("/a")), "no reader fills"},
		"a body of any type": {refusal(declares[struct{ Body any }]("/a")), "no arms"},
		"an arm with a default": {refusal(declaresArm[struct {
			Rows []struct {
				Notify bool `json:"notify" default:"true"`
			} `json:"rows"`
		}]), "Notify"},
		"an arm with a Resolve": {refusal(declaresArm[struct{ Filters []ExclusiveFilters }]), "ExclusiveFilters"},
	} {
		if !strings.Contains(test.said, test.want) || !strings.Contains(test.said, "POST /a") || !strings.Contains(test.said, "scratch") {
			t.Errorf("%s: the declaration said %q, want a refusal that names %q, the operation and its module", name, test.said, test.want)
		}
	}
	for name, said := range map[string]string{
		"two embedded structs that each have a Resolve": refusal(declares[struct {
			ExclusiveFilters
			OwnerKeys
		}]("/a")),
		"one embedded struct that has one": refusal(declares[EmbeddedFilters]("/a")),
	} {
		if said != "" {
			t.Errorf("%s is refused: %s", name, said)
		}
	}
}

type ExportedA struct {
	A string `query:"a"`
}

func declares[I any](path string) func() {
	return func() {
		set := NewSet("scratch", Policy{})
		Declare(set, Operation[I, struct{}]{Huma: huma.Operation{Method: http.MethodPost, Path: path}})
		set.Operations()
	}
}

func declaresArm[A any]() {
	Declare(NewSet("scratch", Policy{}), Operation[struct{ Body any }, struct{}]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/a"}, Body: BodyForm{Kind: BodyStateUnion, Arms: map[string]reflect.Type{"wet": reflect.TypeFor[A]()}},
	})
}

func TestAnInputsChainIsNotReadBeforeItsHandler(t *testing.T) {
	defer func() {
		if said, _ := recover().(string); !strings.Contains(said, "RequestOf") {
			t.Errorf("an empty chain said %q, want it to name RequestOf", said)
		}
	}()
	new(Chain).Callers()
}

func TestABodyIsReadOneWay(t *testing.T) {
	type body struct {
		Title string `json:"title"`
	}
	for sent, want := range map[string]string{
		`{"title":"a \ud83d\ude00","other":1}`: "a 😀", `{"Title":"t"}`: "", `null`: "",
		`{"title":"\ud800b"}`: "\ufffdb", "{\"title\":\"\xffb\"}": "\ufffdb",
	} {
		var into body
		if err := ReadJSON([]byte(sent), &into); err != nil || into.Title != want {
			t.Errorf("%s read as %q, %v, want %q", sent, into.Title, err, want)
		}
	}
	for _, sent := range []string{``, `{`, `{} {}`, `{"title":1}`, `{"title":"a","title":"b"}`, `{"other":{"a":1,"a":2}}`, `{"other":"\u0000"}`} {
		if err := ReadJSON([]byte(sent), new(body)); err == nil {
			t.Errorf("%q is read, want it refused", sent)
		}
	}
}

func TestABodyThatCannotBeReadIsRefusedByItsMember(t *testing.T) {
	type link struct {
		Count int       `json:"count"`
		Since time.Time `json:"since"`
	}
	type body struct {
		Title string   `json:"title"`
		Ready *bool    `json:"ready"`
		Share float64  `json:"share"`
		Tags  []string `json:"tags"`
		Links []link   `json:"links"`
	}
	for sent, want := range map[string][2]string{
		`{"title":1}`:                  {"title", "body.title: expected string"},
		`{"ready":"yes"}`:              {"ready", "body.ready: expected boolean"},
		`{"share":"half"}`:             {"share", "body.share: expected number"},
		`{"tags":"a"}`:                 {"tags", "body.tags: expected array"},
		`{"links":[{"count":"1"}]}`:    {"links", "body.links[0].count: expected integer"},
		`{"links":[{},{"count":1.5}]}`: {"links", "body.links[1].count: expected integer"},
		`{"links":[{"since":5}]}`:      {"links", "body.links[0].since: expected string"},
		`{"links":[5]}`:                {"links", "body.links[0]: expected object"},
		`[]`:                           {"", "body: expected object"},
		`{"title":"a","title":"b"}`:    {"title", `duplicate object member name "title"`},
		`{"title":"a"`:                 {"", "unexpected EOF"},
	} {
		err := ReadJSON([]byte(sent), new(body))
		if err == nil {
			t.Errorf("%s is read, want it refused", sent)
			continue
		}
		refused, ok := errors.AsType[*apicode.Refused](RefuseBody(err))
		if !ok || refused.Code != apicode.InvalidInput || refused.Input != want[0] || !strings.Contains(refused.Message, want[1]) {
			t.Errorf("%s is refused as %+v, want INVALID_INPUT for %q that says %q", sent, refused, want[0], want[1])
		}
	}
}

func TestHumaRefusesAKeyThatItsInputDoesNotHold(t *testing.T) {
	binding := Bind(Operation[struct{}, struct{}]{Huma: huma.Operation{Method: http.MethodPost, Path: "/bare"}, Policy: Policy{Versions: OnlyV2}},
		func(context.Context, *struct{}) (*struct{}, error) { return &struct{}{}, nil }, Hooks{})
	binding.shape.keys = []inputField{{name: "passed", field: reflect.StructField{Type: reflect.TypeFor[string]()}}}
	handler := serveRead(t, false, binding)
	for target, status := range map[string]int{"/api/v2/bare?session=s": http.StatusNoContent, "/api/v2/bare?session=s&passed=1": http.StatusBadRequest} {
		if answer := sendRead(handler, target, "", nil); answer.Code != status {
			t.Errorf("%s answered %d %s, want %d", target, answer.Code, answer.Body, status)
		}
	}
}

func TestTheKeysOfAQueryThatHumaReads(t *testing.T) {
	ClosedSets["read-test-kind"] = []string{"a", "b"}
	t.Cleanup(func() { delete(ClosedSets, "read-test-kind") })
	keys := QueryKeys(reflect.TypeOf(readOperation.Facts().Query))
	for name, want := range map[string]QueryField{
		"labels": {Key: "labels", Comma: true},
		"name":   {Key: "name"},
		"sort":   {Key: "sort", Enum: []string{"name"}},
	} {
		got, declared := keys.Field(name)
		if !declared || got.Comma != want.Comma || !slices.Equal(got.Enum, want.Enum) {
			t.Errorf("the key %s is %+v (declared: %t), want %+v", name, got, declared, want)
		}
	}
	if _, declared := keys.Field("unstated"); declared {
		t.Error("a key that the query does not hold is declared")
	}
}

func TestHumaHoldsAPageWhoseRowsAreRenderedToItsOwnBound(t *testing.T) {
	type input struct {
		Chain
		Limit   int      `query:"limit" minimum:"1" maximum:"200" default:"50"`
		Include []string `query:"include" enum:"body,text" renders:"body"`
	}
	heard := 0
	server := serveRead(t, false, Bind(Operation[input, struct{}]{
		Huma:   huma.Operation{Method: http.MethodPost, Path: "/rendered"},
		Policy: Policy{Versions: OnlyV2, List: ListBounds{Default: 50, Max: 200}},
	}, func(_ context.Context, in *input) (*struct{}, error) { heard = in.Limit; return nil, nil }, Hooks{}))
	for query, want := range map[string]int{
		"": 50, "?include=text": 50, "?include=text&limit=21": 21,
		"?include=body": IncludedPageMax, "?include=text,body": IncludedPageMax, "?include=body&limit=20": 20, "?include=body&limit=3": 3,
		"?include=body&limit=21": 0, "?include=text,body&limit=200": 0,
	} {
		heard = 0
		answer := sendRead(server, "/api/v2/rendered"+query, "", nil)
		if heard != want {
			t.Errorf("%q: the handler heard a limit of %d, want %d; the answer is %d %s", query, heard, want, answer.Code, answer.Body)
		}
		if refused := want == 0; refused && (answer.Code != http.StatusBadRequest || !strings.Contains(answer.Body.String(), "from 1 to 20 with include=body")) {
			t.Errorf("%q: the answer is %d %s, want a refusal that says the bound", query, answer.Code, answer.Body)
		}
	}
}
