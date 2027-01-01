package routing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

func hookOperation(path string) Operation[windowInput, windowOutput] {
	return hookThatTakes[struct{}, struct{}](path, nil, RequestBody{})
}

func hookThatTakes[Q, B any](path string, query any, body RequestBody) Operation[In[Q, B], windowOutput] {
	return Operation[In[Q, B], windowOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: path}, Policy: Policy{TestHook: true}, Query: query, Body: body,
	}
}

func answersNothing[Q, B any](context.Context, *In[Q, B]) (*windowOutput, error) {
	return &windowOutput{}, nil
}

func TestATestHookIsServedAtItsTwinUnderV2(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ path, v1, v2, id string }{
		{"/github/_test/age", "/api/v1/github/_test/age", "/api/v2/_test/github/age", "postApiV2TestGithubAge"},
		{"/artifacts/{id}/_test/block-cut", "/api/v1/artifacts/{id}/_test/block-cut", "/api/v2/_test/artifacts/{id}/block-cut", "postApiV2TestArtifactsByIdBlockCut"},
		{"/settings/new-issue/_test", "/api/v1/settings/new-issue/_test", "/api/v2/_test/settings/new-issue", "postApiV2TestSettingsNewIssue"},
	} {
		facts := hookOperation(test.path).Facts()
		atV1, _ := facts.Registration(1)
		atV2, _ := facts.Registration(2)
		if atV1.Path != test.v1 || atV2.Path != test.v2 {
			t.Errorf("the hook %s is served at %s and %s, want %s and %s", test.path, atV1.Path, atV2.Path, test.v1, test.v2)
		}
		if atV2.OperationID != test.id {
			t.Errorf("the hook %s has the ID %s at /api/v2, want %s", test.path, atV2.OperationID, test.id)
		}
		if facts.Decoded() {
			t.Errorf("the decoder reads the request of the hook %s, which its own handler parses", test.path)
		}
	}
}

func composeHooks(t *testing.T, hooks bool, bindings ...Binding) (*http.ServeMux, error) {
	t.Helper()
	config := huma.DefaultConfig("routing test", "1")
	config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
	config.CreateHooks = nil
	layer := testLayer(nil, func(r *http.Request) *Request { return &Request{PathValue: r.PathValue, Version: 2} }, nil)
	layer.TestHooks = hooks
	mux := http.NewServeMux()
	return mux, Compose(humago.New(mux, config), layer, bindings)
}

func TestATestHookIsServedOnlyWithTheTestHooksFlag(t *testing.T) {
	t.Parallel()
	hook := hookOperation("/artifacts/{id}/_test/window")
	answers := func(_ context.Context, in *windowInput) (*windowOutput, error) {
		output := &windowOutput{}
		output.Body.Window = in.Path("id")
		return output, nil
	}
	plain := windowOperation("/window", false)
	for _, hooks := range []bool{true, false} {
		mux, err := composeHooks(t, hooks, Bind(hook, answers, Hooks{}), Bind(plain, answers, Hooks{}))
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(mux)
		answer, err := hook.Call(t.Context(), server.Client(), server.URL, []string{"a-1"}, nil, nil)
		if hooks && (err != nil || answer.Status != http.StatusOK || answer.Output.Body.Window != "a-1") {
			t.Errorf("the hook's own client call answered %+v, %v, want the hook's 200 at its twin", answer, err)
		}
		if !hooks && answer.Status != http.StatusNotFound {
			t.Errorf("without the flag the hook answered %d, want 404", answer.Status)
		}
		if answer, err := plain.Call(t.Context(), server.Client(), server.URL, nil, nil, nil); err != nil || answer.Status != http.StatusOK {
			t.Errorf("with the flag %t the operation that is no hook answered %+v, %v, want its 200", hooks, answer, err)
		}
		server.Close()
	}
}

func TestATestHookThatTakesInputNeedsAReader(t *testing.T) {
	t.Parallel()
	reader := func(*http.Request) (any, error) { return nil, nil }
	queried := hookThatTakes[versionQuery, struct{}]("/_test/queried", versionQuery{}, RequestBody{})
	bodied := hookThatTakes[struct{}, boundBody]("/_test/bodied", nil, RequestBody{Kind: BodyJSON, Type: boundBody{}})
	for _, test := range []struct {
		name    string
		binding Binding
		refused bool
	}{
		{"no query and no body", Bind(hookOperation("/_test/bare"), answersNothing, Hooks{}), false},
		{"a query and no reader", Bind(queried, answersNothing, Hooks{}), true},
		{"a body and no reader", Bind(bodied, answersNothing, Hooks{}), true},
		{"a query and a reader", Bind(queried, answersNothing, Hooks{}).WithInputReader(reader), false},
	} {
		_, err := composeHooks(t, true, test.binding)
		if refused := err != nil; refused != test.refused || refused && !(strings.Contains(err.Error(), test.binding.Facts().Ref.Path) && strings.Contains(err.Error(), "reader")) {
			t.Errorf("a hook with %s: the composition answered %v, want a refusal naming it and the reader: %t", test.name, err, test.refused)
		}
	}
}
