package resource_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func init() { humaconfig.SetErrors(routing.ErrorOf) }

type shelf struct {
	Name string `json:"name"`
}

type shelves struct {
	Items []shelf `json:"items"`
}

type newShelf struct {
	Name string `json:"name" required:"true" minLength:"1"`
}

type listInput struct {
	routing.Chain
	resource.OffsetPage
	Prefix string `query:"prefix"`
}

type createInput struct {
	routing.Chain
	Body newShelf
}

type changeInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body newShelf
}

type deleteInput struct {
	routing.Chain
	ID   string `path:"id"`
	Body *resource.ActorInput
}

type (
	listAnswer struct{ Body shelves }
	answer     struct{ Body shelf }
)

// TestAKindIsServedUnderItsPolicies serves a made-up kind under each policy of it. Each handler gets the
// page, the filter, the id and the body that the request gave, and Huma refuses a page past its bound.
func TestAKindIsServedUnderItsPolicies(t *testing.T) {
	set := routing.NewSet("shelves", routing.Policy{})
	kind := resource.Kind{Policy: routing.Policy{Resource: "shelves", IDs: &routing.IDRoute{Reason: "a shelf's id is its name"}}}
	list := routing.Declare(set, routing.Operation[listInput, listAnswer]{
		Huma: huma.Operation{Method: http.MethodGet, Path: "/shelves"}, Policy: kind.List(resource.OffsetRefusals...),
	})
	create := routing.Declare(set, routing.Operation[createInput, answer]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/shelves", DefaultStatus: http.StatusCreated}, Policy: kind.Create(),
	})
	change := routing.Declare(set, routing.Operation[changeInput, answer]{
		Huma: huma.Operation{Method: http.MethodPatch, Path: "/shelves/{id}"}, Policy: kind.WriteOne(),
	})
	remove := routing.Declare(set, routing.Operation[deleteInput, struct{}]{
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
		routing.Bind(list, func(_ context.Context, in *listInput) (*listAnswer, error) {
			name := fmt.Sprintf("%s %d %d", in.Prefix, in.Limit, in.Offset)
			return &listAnswer{Body: shelves{Items: []shelf{{name}}}}, nil
		}, routing.Hooks{}),
		routing.Bind(create, func(_ context.Context, in *createInput) (*answer, error) {
			return &answer{Body: shelf(in.Body)}, nil
		}, routing.Hooks{}),
		routing.Bind(change, func(_ context.Context, in *changeInput) (*answer, error) {
			return &answer{Body: shelf{in.ID + " to " + in.Body.Name}}, nil
		}, routing.Hooks{}),
		routing.Bind(remove, func(_ context.Context, in *deleteInput) (*struct{}, error) {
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

// TestEachPolicyOfAKindKeepsWhatTheKindStates: the refusals that a kind shares reach each operation, its
// key and its ids reach the operations that take them, and its list alone reads over every project and on
// the request pool.
func TestEachPolicyOfAKindKeepsWhatTheKindStates(t *testing.T) {
	down := apicode.Refusal{Condition: apicode.PriorityInputInvalid, Code: apicode.PriorityInput}
	missing := apicode.Refusal{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound}
	own := apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
	ids := &routing.IDRoute{Reason: "a shelf's id is its name"}
	kind := resource.Kind{Policy: routing.Policy{Key: "{shelf}", IDs: ids, CrossProject: true, OnRequestPool: true, Refusals: []apicode.Refusal{down}}, Missing: missing}
	for _, test := range []struct {
		name     string
		policy   routing.Policy
		refusals []apicode.Refusal
		ids      *routing.IDRoute
		list     bool
	}{
		{"the list", kind.List(own), []apicode.Refusal{down, own}, nil, true},
		{"the create", kind.Create(own), []apicode.Refusal{down, own}, nil, false},
		{"the write of one", kind.WriteOne(own), []apicode.Refusal{down, missing, own}, ids, false},
	} {
		got := test.policy
		if !reflect.DeepEqual(got.Refusals, test.refusals) || got.Key != "{shelf}" || got.IDs != test.ids || got.OnRequestPool != test.list || got.CrossProject != test.list {
			t.Errorf("%s has the refusals %v, the key %s, the ids %v, the request pool %t and every project %t, want %v, {shelf}, %v, %t and %t",
				test.name, got.Refusals, got.Key, got.IDs, got.OnRequestPool, got.CrossProject, test.refusals, test.ids, test.list, test.list)
		}
	}
}
