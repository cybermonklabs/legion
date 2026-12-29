package routing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

// api reads the version and the served pattern of an operation from its Huma path, so the chain
// and the request value are both built from the path the operation is registered at.
func TestTheLayerGetsTheOperationAtTheVersionItServes(t *testing.T) {
	op := boundOperation("/things/{id}")
	for version, want := range map[int]string{1: "/api/v1/things/{id}", 2: "/api/v2/things/{id}"} {
		var chained, read OperationFacts
		layer := Layer{
			Chain: func(facts OperationFacts, _ Hooks) func(http.Handler) http.Handler {
				chained = facts
				return func(h http.Handler) http.Handler { return h }
			},
			Request: func(_ *http.Request, facts OperationFacts) *Request {
				read = facts
				return &Request{Version: version}
			},
			Needs: func(OperationFacts) HookNeeds { return HookNeeds{} },
		}
		config := huma.DefaultConfig("routing test", "1")
		config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
		mux := http.NewServeMux()
		binding := Bind(op, func(context.Context, *boundInput) (*boundOutput, error) {
			return &boundOutput{Status: http.StatusOK}, nil
		}, Hooks{})
		if _, err := Compose(humago.New(mux, config), version, layer, []Binding{binding}); err != nil {
			t.Fatal(err)
		}
		mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, want[:len(want)-len("{id}")]+"7", nil))
		for part, facts := range map[string]OperationFacts{"the chain": chained, "the request value": read} {
			if facts.Huma.Path != want || facts.Huma.OperationID != OperationID(http.MethodPost, want) {
				t.Errorf("/api/v%d: %s is built from %q with the ID %q, want %q with its own", version, part, facts.Huma.Path, facts.Huma.OperationID, want)
			}
			if facts.Ref != op.Ref() {
				t.Errorf("/api/v%d: %s names the operation %v, want %v at both versions", version, part, facts.Ref, op.Ref())
			}
		}
	}
}

func TestABindingGivesTheCompositionItsHooksAndWhetherItIsHandled(t *testing.T) {
	typed := boundOperation("/typed")
	generated := Generated(Operation[generatedInput, generatedOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/generated"}})
	hooks := Hooks{Project: func(context.Context, *http.Request) (string, bool, error) { return "CORE", true, nil }}
	for _, test := range []struct {
		name    string
		binding Binding
		handled bool
	}{
		{"a typed handler", Bind(typed, func(context.Context, *boundInput) (*boundOutput, error) { return nil, nil }, hooks), true},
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
