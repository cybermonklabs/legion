package resource_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func init() {
	humaconfig.SetErrors(func(_ huma.Context, status int, message string, _ ...error) huma.StatusError {
		return routing.NewProblem(status, "REFUSED", message, nil, nil)
	})
}

type shelf struct {
	Name string `json:"name"`
}

type shelves struct {
	Items []shelf `json:"items"`
}

type newShelf struct {
	Name string `json:"name" required:"true" minLength:"1"`
}

type shelfList struct {
	routing.Chain
	resource.Page
	Names
}

// Names are the filters of the list of shelves.
type Names struct {
	Prefix string `query:"prefix"`
}

// TestAKindOfThingIsServedFromItsOneDeclaration binds the four operations of a made-up kind. Each
// handler gets the page, the filters, the id and the body that the request gave, and each operation
// answers with the status of its method.
func TestAKindOfThingIsServedFromItsOneDeclaration(t *testing.T) {
	set := routing.NewSet("shelves", routing.Policy{})
	kind := resource.Kind[shelf]{Path: "/shelves", ID: "a shelf's id is its name"}
	list := resource.List[shelfList, shelves](set, kind, "The shelves.")
	create := resource.Create[newShelf](set, kind, "Makes a shelf.")
	change := resource.Change[newShelf](set, kind, "Changes a shelf.")
	remove := resource.Delete(set, kind, "Deletes a shelf.")

	mux := http.NewServeMux()
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		},
		Request: func(r *http.Request) *routing.Request {
			return &routing.Request{PathValue: r.PathValue, Headers: r.Header}
		},
	}
	deleted := ""
	err := routing.Compose(humaconfig.API(mux, humaconfig.New(routing.NewRegistry(nil))), layer, []routing.Binding{
		routing.BindPlain(list, func(_ context.Context, in *shelfList) (*resource.Answer[shelves], error) {
			name := fmt.Sprintf("%s %d %d", in.Prefix, in.Limit, in.Offset)
			return &resource.Answer[shelves]{Body: shelves{Items: []shelf{{name}}}}, nil
		}, routing.Hooks{}),
		routing.BindPlain(create, func(_ context.Context, in *resource.New[newShelf]) (*resource.Answer[shelf], error) {
			return &resource.Answer[shelf]{Body: shelf(in.Body)}, nil
		}, routing.Hooks{}),
		routing.BindPlain(change, func(_ context.Context, in *resource.Edit[newShelf]) (*resource.Answer[shelf], error) {
			return &resource.Answer[shelf]{Body: shelf{in.ID + " to " + in.Body.Name}}, nil
		}, routing.Hooks{}),
		routing.BindPlain(remove, func(_ context.Context, in *resource.One) (*struct{}, error) {
			deleted = fmt.Sprintf("%s, with a body: %t", in.ID, in.Body != nil)
			return nil, nil
		}, routing.Hooks{}),
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		method, path, body, want string
	}{
		{http.MethodGet, "/shelves", "", `200 {"items":[{"name":" 50 0"}]}`},
		{http.MethodGet, "/shelves?prefix=a&limit=3&offset=4", "", `200 {"items":[{"name":"a 3 4"}]}`},
		{http.MethodPost, "/shelves", `{"name":"oak"}`, `201 {"name":"oak"}`},
		{http.MethodPatch, "/shelves/oak", `{"name":"elm"}`, `200 {"name":"oak to elm"}`},
		{http.MethodDelete, "/shelves/oak", "", "204 "},
	} {
		request := httptest.NewRequest(test.method, "/api/v2"+test.path, strings.NewReader(test.body))
		if test.body != "" {
			request.Header.Set("Content-Type", "application/json")
		}
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, request)
		if got := fmt.Sprintf("%d %s", recorder.Code, strings.TrimSpace(recorder.Body.String())); got != test.want {
			t.Errorf("%s %s answers %s, want %s", test.method, test.path, got, test.want)
		}
	}
	if want := "oak, with a body: false"; deleted != want {
		t.Errorf("the delete got %q, want %q", deleted, want)
	}

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v2/shelves?limit=201", nil))
	if recorder.Code < 400 || recorder.Code > 499 {
		t.Errorf("a page of 201 answers %d, want a refusal: a list holds at most 200", recorder.Code)
	}
}
