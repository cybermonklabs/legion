package routing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

// The server reads the version and the served pattern of an operation from its Huma path, so its chain
// is built from the path that the operation is registered at.
func TestTheLayerGetsTheOperationAtEachVersionItServes(t *testing.T) {
	t.Parallel()
	op := boundItem("/things/{id}")
	chained := map[string]OperationFacts{}
	mux := compose(t, func(facts OperationFacts) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				chained[r.URL.Path] = facts
				next.ServeHTTP(w, r)
			})
		}
	}, func(r *http.Request) *Request { return &Request{PathValue: r.PathValue} }, Bind(op, func(context.Context, *BoundItemInput) (*boundOutput, error) {
		return &boundOutput{Status: http.StatusOK}, nil
	}, Hooks{}))
	for sent, want := range map[string]string{"/api/v1/things/7": "/api/v1/things/{id}", "/api/v2/things/7": "/api/v2/things/{id}"} {
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, sent, nil))
		facts := chained[sent]
		if facts.Huma.Path != want || facts.Huma.OperationID != OperationID(http.MethodPost, want) {
			t.Errorf("the chain of %s is built from %q with the ID %q, want %q with its own", sent, facts.Huma.Path, facts.Huma.OperationID, want)
		}
		if facts.Ref != op.Ref() {
			t.Errorf("the chain of %s names the operation %v, want %v at both versions", sent, facts.Ref, op.Ref())
		}
	}
}

func TestABindingGivesTheCompositionItsHooksAndWhetherItIsHandled(t *testing.T) {
	t.Parallel()
	typed := boundOperation("/typed")
	generated := Generated(Operation[generatedInput, generatedOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/generated"}})
	hooks := Hooks{Project: func(context.Context, PathValues) (string, bool, error) { return "CORE", true, nil }}
	for _, test := range []struct {
		name    string
		binding Binding
		handled bool
	}{
		{"a typed handler", Bind(typed, func(context.Context, *BoundInput) (*boundOutput, error) { return nil, nil }, hooks), true},
		{"no typed handler", Bind(typed, nil, hooks), false},
		{"a generated operation's handler", BindHandler(generated, func(http.ResponseWriter, *http.Request) {}, hooks), true},
		{"no generated operation's handler", BindHandler(generated, nil, hooks), false},
	} {
		if test.binding.Handled() != test.handled {
			t.Errorf("%s: Handled = %t, want %t", test.name, !test.handled, test.handled)
		}
		given := test.binding.Hooks()
		if given.Project == nil || given.DocumentOwner != nil || given.ID != nil {
			t.Errorf("%s: its hooks are %+v, want the Project hook it was bound with alone", test.name, given)
			continue
		}
		if project, private, _ := given.Project(t.Context(), nil); project != "CORE" || !private {
			t.Errorf("%s: its Project hook answers %q, private %t, want the bound hook's CORE, private", test.name, project, private)
		}
	}
}
