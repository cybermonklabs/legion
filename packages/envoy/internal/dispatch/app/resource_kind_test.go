package app_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type shelf struct {
	Name string `json:"name"`
}

type shelves struct {
	Items []shelf `json:"items"`
}

type newShelf struct {
	Name string `json:"name" required:"true" minLength:"1"`
}

type listShelves struct {
	routing.Chain
	resource.OffsetPage
	Prefix string `query:"prefix"`
}

type createShelf struct {
	routing.Chain
	Body newShelf
}

type changeShelf struct {
	routing.Chain
	ID   string `path:"id"`
	Body newShelf
}

type deleteShelf struct {
	routing.Chain
	ID   string `path:"id"`
	Body *resource.ActorInput
}

type (
	shelvesAnswer struct{ Body shelves }
	shelfAnswer   struct{ Body shelf }
)

// TestAKindIsServedUnderItsPolicies serves a made-up kind under each policy of it. Each handler gets the
// page, the filter, the id and the body that the request gave, and Huma refuses a page past its bound.
func TestAKindIsServedUnderItsPolicies(t *testing.T) {
	set := routing.NewSet("shelves", routing.Policy{})
	kind := resource.Kind{Policy: routing.Policy{Resource: "shelves", IDs: &routing.IDRoute{Reason: "a shelf's id is its name"}}}
	list := routing.Declare(set, routing.Operation[listShelves, shelvesAnswer]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/shelves"}, Policy: kind.List(resource.OffsetRefusals...),
	})
	create := routing.Declare(set, routing.Operation[createShelf, shelfAnswer]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/shelves", DefaultStatus: http.StatusCreated}, Policy: kind.Create(),
	})
	change := routing.Declare(set, routing.Operation[changeShelf, shelfAnswer]{
		Huma: huma.Operation{Method: http.MethodPatch, Path: "/shelves/{id}"}, Policy: kind.WriteOne(),
	})
	remove := routing.Declare(set, routing.Operation[deleteShelf, struct{}]{
		Huma: huma.Operation{Method: http.MethodDelete, Path: "/shelves/{id}", DefaultStatus: http.StatusNoContent}, Policy: kind.WriteOne(),
	})

	mux, refused := http.NewServeMux(), ""
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		},
		Request: func(r *http.Request) *routing.Request {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			return &routing.Request{PathValue: r.PathValue, Headers: r.Header, Raw: raw, Version: 2, Problem: func(_ context.Context, _ string, err error) *routing.Problem {
				refusal, held := errors.AsType[*apicode.Refused](err)
				if !held {
					t.Errorf("the request is answered %v, want a refusal with a code", err)
					return routing.NewProblem(http.StatusInternalServerError, "", "", nil, nil)
				}
				refused = refusal.Code.Name()
				return routing.NewProblem(refusal.Code.Status(), refused, refusal.Message, nil, nil)
			}}
		},
	}
	deleted := ""
	err := routing.Compose(humaconfig.API(mux, humaconfig.New(routing.NewRegistry(nil))), layer, []routing.Binding{
		routing.Bind(list, func(_ context.Context, in *listShelves) (*shelvesAnswer, error) {
			name := fmt.Sprintf("%s %d %d", in.Prefix, in.Limit, in.Offset)
			return &shelvesAnswer{Body: shelves{Items: []shelf{{name}}}}, nil
		}, routing.Hooks{}),
		routing.Bind(create, func(_ context.Context, in *createShelf) (*shelfAnswer, error) {
			return &shelfAnswer{Body: shelf(in.Body)}, nil
		}, routing.Hooks{}),
		routing.Bind(change, func(_ context.Context, in *changeShelf) (*shelfAnswer, error) {
			return &shelfAnswer{Body: shelf{in.ID + " to " + in.Body.Name}}, nil
		}, routing.Hooks{}),
		routing.Bind(remove, func(_ context.Context, in *deleteShelf) (*struct{}, error) {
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
	if want := apicode.InvalidInput.Name(); recorder.Code != http.StatusBadRequest || refused != want {
		t.Errorf("a page of 201 answers %d %s, want 400 %s: a list holds at most 200", recorder.Code, refused, want)
	}
}
