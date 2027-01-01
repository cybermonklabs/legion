package routing_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func TestOneDeclarationUnderTodaysDecoder(t *testing.T) {
	mux := http.NewServeMux()
	query, err := routing.CompileQuery(routing.QueryOf[AddRemarkInput]())
	if err != nil {
		t.Fatal(err)
	}
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		},
		Request: func(r *http.Request) *routing.Request {
			into := reflect.New(query.Type).Elem()
			given, _ := url.ParseQuery(r.URL.RawQuery)
			for _, field := range query.Fields {
				values, present := given[field.Key]
				if _, refusal := field.Decode(values, present, into.FieldByIndex(field.Index), routing.ListBounds{}); refusal != nil {
					t.Fatalf("%+v", refusal)
				}
			}
			raw, _ := io.ReadAll(r.Body)
			var body NewRemark
			_ = json.Unmarshal(raw, &body)
			return &routing.Request{Query: into.Interface(), Body: body, PathValue: r.PathValue, Callers: routing.Callers{Person: func() (any, error) { return "ann", nil }}}
		},
	}
	api := humaconfig.API(mux, humaconfig.New(routing.NewRegistry(nil)))
	if err := routing.Compose(api, layer, []routing.Binding{routing.BindDecoded(AddRemark, addRemark, routing.Hooks{})}); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/issues/INFRA-1/scratch-remarks?notify=true", strings.NewReader(`{"body":"`+strings.Repeat("a", 21)+`"}`)))
	t.Logf("%d %s", w.Code, w.Body)
	if w.Code != 201 || !strings.Contains(w.Body.String(), `"notify=true","issue":"INFRA-1"`) {
		t.Error("the same declaration does not serve under the decoder")
	}
}

type listInput struct {
	Issue routing.Optional[string] `query:"issue"`
	Tags  []string                 `query:"tags"`
	Limit int                      `query:"limit" minimum:"0" maximum:"200" default:"50"`
}

func TestOptionalAndLimits(t *testing.T) {
	op := routing.DeclarePlain(routing.NewSet("list", routing.Policy{}), routing.Operation[listInput, AddRemarkOutput]{Huma: huma.Operation{Method: "POST", Path: "/list"}})
	mux, api := server(t, routing.BindPlain(op, func(_ context.Context, in *listInput) (*AddRemarkOutput, error) {
		return &AddRemarkOutput{Remark{ID: fmt.Sprintf("%+v", *in)}}, nil
	}, routing.Hooks{}))
	for _, q := range []string{"", "?issue=", "?issue=A&tags=x,y&limit=3", "?limit=201", "?limit=3&limit=4"} {
		got, _ := ask(mux, "ann", "/api/v2/list"+q, "")
		t.Logf("%-28s %s", q, got)
	}
	stated, _ := json.Marshal(api.OpenAPI().Paths["/api/v2/list"].Post.Parameters)
	t.Logf("%s", stated)
}

// A status that the handler leaves out, in the form of #21792.
func TestNoStatus(t *testing.T) {
	mux, _ := server(t, routing.Bind(oldRemark, func(_ context.Context, in *oldInput) (*oldOutput, error) {
		return &oldOutput{Body: Remark{}}, nil
	}, routing.Hooks{}))
	defer func() { t.Logf("no Status set: panic %v", recover()) }()
	got, _ := ask(mux, "ann", "/api/v2/issues/INFRA-1/old-remarks", `{"body":"x"}`)
	t.Logf("no Status set: %s", got)
}
