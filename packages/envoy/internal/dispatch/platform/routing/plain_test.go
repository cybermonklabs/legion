package routing_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var Operations = routing.NewSet("plain", routing.Policy{})

// ---- the declaration in plain Huma
type NewRemark struct {
	Body string `json:"body" required:"true" minLength:"1" maxLength:"20"`
}

type Remark struct {
	ID    string `json:"id"`
	Issue string `json:"issue"`
	Body  string `json:"body"`
	By    string `json:"by"`
}

type AddRemarkInput struct {
	routing.Chain
	Key    string `path:"key"`
	Notify bool   `query:"notify"`
	Body   NewRemark
}

type AddRemarkOutput struct{ Body Remark }

var AddRemark = routing.DeclarePlain(Operations, routing.Operation[AddRemarkInput, AddRemarkOutput]{
	Huma: huma.Operation{Method: http.MethodPost, Path: "/issues/{key}/scratch-remarks", DefaultStatus: http.StatusCreated, Description: "Add a remark to an issue."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
	},
})

func addRemark(ctx context.Context, in *AddRemarkInput) (*AddRemarkOutput, error) {
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	return &AddRemarkOutput{Remark{ID: fmt.Sprint("notify=", in.Notify), Issue: in.Key, Body: in.Body.Body, By: person.(string)}}, nil
}

// ---- the same operation in the form of #21792, with the same limits in its tags
type oldInput = routing.In[oldQuery, NewRemark]
type oldQuery struct {
	Notify bool `query:"notify"`
}
type oldOutput struct {
	Status int
	Body   Remark
}

var oldRemark = routing.Declare(routing.NewSet("old", routing.Policy{}), routing.Operation[oldInput, oldOutput]{
	Huma:    huma.Operation{Method: http.MethodPost, Path: "/issues/{key}/old-remarks"},
	Query:   oldQuery{},
	Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: NewRemark{}},
	Answers: routing.AnswerSet{Status: http.StatusCreated, Response: Remark{}},
})

// oldWrong names four types that disagree with the ones its handler and its answer use.
var oldWrong = routing.Declare(routing.NewSet("wrong", routing.Policy{}), routing.Operation[oldInput, oldOutput]{
	Huma: huma.Operation{Method: http.MethodPost, Path: "/issues/{key}/wrong-remarks"},
	Query: struct {
		X string `query:"x"`
	}{},
	Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: Remark{}},
	Answers: routing.AnswerSet{Status: http.StatusAccepted, Response: NewRemark{}},
})

// ---- what the server supplies once
func init() {
	humaconfig.SetErrors(func(ctx huma.Context, status int, message string, errs ...error) huma.StatusError {
		if ctx == nil {
			return routing.NewProblem(status, "", message, nil, nil)
		}
		refuse := func(status int, code, text string, more map[string]any) huma.StatusError {
			body := map[string]any{"code": code, "error": text}
			for k, v := range more {
				body[k] = v
			}
			return routing.NewProblem(status, code, text, body, nil)
		}
		for _, err := range errs {
			detail, ok := errors.AsType[*huma.ErrorDetail](err)
			if !ok {
				continue
			}
			if key, query := strings.CutPrefix(detail.Location, "query."); query {
				if detail.Message == "unknown query parameter" {
					var declared []string
					for _, p := range ctx.Operation().Parameters {
						if p.In == "query" {
							declared = append(declared, p.Name)
						}
					}
					return refuse(400, "QUERY_KEY_UNKNOWN", fmt.Sprintf("this route does not declare the query key %q; it declares %s", key, strings.Join(declared, ", ")), map[string]any{"key": key, "declared": declared})
				}
				return refuse(400, "INVALID_QUERY", key+": "+detail.Message, nil)
			}
			return refuse(400, "INVALID_BODY", detail.Location+": "+detail.Message, nil)
		}
		return refuse(status, "INTERNAL", message, nil)
	})
}

type watched struct {
	io.Reader
	reads int
}

func (w *watched) Read(b []byte) (int, error) { w.reads++; return w.Reader.Read(b) }

func server(t *testing.T, bindings ...routing.Binding) (*http.ServeMux, huma.API) {
	mux := http.NewServeMux()
	config := humaconfig.New(routing.NewRegistry(nil))
	config.Formats["application/json"] = huma.Format{Marshal: config.Formats["application/json"].Marshal, Unmarshal: json.Unmarshal}
	config.FieldsOptionalByDefault, config.AllowAdditionalPropertiesByDefault = true, true
	api := humaconfig.API(mux, config)
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(facts routing.OperationFacts) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if facts.Policy.Caller.Kind == routing.CallerSignedIn && r.Header.Get("Who") == "" {
						http.Error(w, `{"code":"UNAUTHENTICATED"}`, 401)
						return
					}
					raw, _ := io.ReadAll(r.Body)
					if bytes.Contains(raw, []byte("forbidden by the policy")) {
						http.Error(w, `{"code":"FORBIDDEN"}`, 403)
						return
					}
					r.Body = io.NopCloser(bytes.NewReader(raw))
					next.ServeHTTP(w, r)
				})
			}
		},
		Request: func(r *http.Request) *routing.Request {
			request := &routing.Request{PathValue: r.PathValue, Headers: r.Header, Callers: routing.Callers{Person: func() (any, error) { return r.Header.Get("Who"), nil }}}
			if strings.Contains(r.URL.Path, "old-remarks") || strings.Contains(r.URL.Path, "wrong-remarks") {
				raw, _ := io.ReadAll(r.Body)
				if strings.Contains(r.URL.Path, "wrong") {
					var body Remark
					_ = json.Unmarshal(raw, &body)
					request.Body = body
				} else {
					var body NewRemark
					_ = json.Unmarshal(raw, &body)
					request.Body = body
				}
			}
			return request
		},
	}
	if err := routing.Compose(api, layer, bindings); err != nil {
		t.Fatal(err)
	}
	return mux, api
}

func ask(mux http.Handler, who, path, body string) (string, *watched) {
	from := &watched{Reader: strings.NewReader(body)}
	r := httptest.NewRequest(http.MethodPost, path, from)
	r.Header.Set("Content-Type", "application/json")
	if who != "" {
		r.Header.Set("Who", who)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return fmt.Sprintf("%d %s %s", w.Code, w.Header().Get("Content-Type"), strings.TrimSpace(w.Body.String())), from
}

func TestPlain(t *testing.T) {
	mux, api := server(t, routing.BindPlain(AddRemark, addRemark, routing.Hooks{}))
	for _, c := range []struct{ name, who, query, body, want string }{
		{"no caller", "", "", `{"body":"x"}`, `401 `},
		{"policy on the body", "ann", "", `{"body":"forbidden by the policy, and much too long"}`, `403 `},
		{"unknown key", "ann", "?nope=1", `{"body":"x"}`, `400 application/json {"code":"QUERY_KEY_UNKNOWN","declared":["notify"],"error":"this route does not declare the query key \"nope\"; it declares notify","key":"nope"}`},
		{"bad value", "ann", "?notify=perhaps", `{"body":"x"}`, `400 application/json {"code":"INVALID_QUERY"`},
		{"too long", "ann", "", `{"body":"` + strings.Repeat("a", 21) + `"}`, `400 application/json {"code":"INVALID_BODY","error":"body.body: expected length \u003c= 20"}`},
		{"absent", "ann", "", `{}`, `400 application/json {"code":"INVALID_BODY","error":"body: expected required property body to be present"}`},
		{"no json", "ann", "", `{`, `400 application/json {"code":"INVALID_BODY"`},
		{"another member is ignored", "ann", "?notify=true", `{"body":"hello","more":1}`, `201 application/json {"id":"notify=true","issue":"INFRA-1","body":"hello","by":"ann"}`},
	} {
		got, from := ask(mux, c.who, "/api/v2/issues/INFRA-1/scratch-remarks"+c.query, c.body)
		t.Logf("%-26s %s", c.name, got)
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s: want %s", c.name, c.want)
		}
		if c.who == "" && from.reads != 0 {
			t.Errorf("the body was read before the caller was refused")
		}
	}
	item := api.OpenAPI().Paths["/api/v2/issues/{key}/scratch-remarks"].Post
	stated, _ := json.MarshalIndent(map[string]any{"parameters": item.Parameters, "requestBody": item.RequestBody, "201": item.Responses["201"], "NewRemark": api.OpenAPI().Components.Schemas.Map()["NewRemark"]}, "", " ")
	t.Logf("the document, from the types alone:\n%s", stated)
	if !slices.ContainsFunc(item.Parameters, func(p *huma.Param) bool { return p.Name == "key" && p.In == "path" }) {
		t.Error("no path parameter")
	}
}

func TestTheFormOf21792(t *testing.T) {
	handler := func(_ context.Context, in *oldInput) (*oldOutput, error) {
		return &oldOutput{Status: 201, Body: Remark{Issue: in.Path("key"), Body: in.Body().Body, ID: in.Path("kye")}}, nil
	}
	mux, _ := server(t, routing.Bind(oldRemark, handler, routing.Hooks{}), routing.Bind(oldWrong, handler, routing.Hooks{}))
	got, _ := ask(mux, "ann", "/api/v2/issues/INFRA-1/old-remarks", `{"body":"`+strings.Repeat("a", 60)+`"}`)
	t.Logf("maxLength 20, a body of 60: %s", got)
	got, _ = ask(mux, "ann", "/api/v2/issues/INFRA-1/old-remarks", `{}`)
	t.Logf("required:true, no body member: %s", got)
	func() {
		defer func() { t.Logf("types that disagree: Declare, Compose said nothing; the request: panic %v", recover()) }()
		got, _ = ask(mux, "ann", "/api/v2/issues/INFRA-1/wrong-remarks", `{"body":"x"}`)
		t.Logf("answered %s", got)
	}()
}
