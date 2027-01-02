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

func hookOperation[I any](path string) Operation[I, windowOutput] {
	return Operation[I, windowOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: path}, Policy: Policy{TestHook: true}}
}

type hookItemInput struct {
	ID string `path:"id"`
}

func TestATestHookIsServedAtItsTwinUnderV2(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ path, v1, v2, id string }{
		{"/github/_test/age", "/api/v1/github/_test/age", "/api/v2/_test/github/age", "postApiV2TestGithubAge"},
		{"/artifacts/{id}/_test/block-cut", "/api/v1/artifacts/{id}/_test/block-cut", "/api/v2/_test/artifacts/{id}/block-cut", "postApiV2TestArtifactsByIdBlockCut"},
		{"/settings/new-issue/_test", "/api/v1/settings/new-issue/_test", "/api/v2/_test/settings/new-issue", "postApiV2TestSettingsNewIssue"},
	} {
		factsOf := hookOperation[struct{}](test.path).Facts
		if strings.Contains(test.path, "{id}") {
			factsOf = hookOperation[hookItemInput](test.path).Facts
		}
		facts := factsOf()
		atV1, _ := facts.Registration(1)
		atV2, _ := facts.Registration(2)
		if atV1.Path != test.v1 || atV2.Path != test.v2 {
			t.Errorf("the hook %s is served at %s and %s, want %s and %s", test.path, atV1.Path, atV2.Path, test.v1, test.v2)
		}
		if atV2.OperationID != test.id {
			t.Errorf("the hook %s has the ID %s at /api/v2, want %s", test.path, atV2.OperationID, test.id)
		}
		facts.ServedBefore = true
		if at, _ := facts.At(2); at.Reader != ReadByModule {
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
	return mux, Compose(humago.New(mux, config), layer, served(bindings))
}

func TestATestHookIsServedOnlyWithTheTestHooksFlag(t *testing.T) {
	t.Parallel()
	hook := hookOperation[hookItemInput]("/artifacts/{id}/_test/window")
	answers := func(_ context.Context, in *hookItemInput) (*windowOutput, error) {
		output := &windowOutput{}
		output.Body.Window = in.ID
		return output, nil
	}
	nothing := func(context.Context, *windowInput) (*windowOutput, error) { return &windowOutput{}, nil }
	plain := windowOperation("/window", false)
	for _, hooks := range []bool{true, false} {
		mux, err := composeHooks(t, hooks, Bind(hook, answers, Hooks{}), Bind(plain, nothing, Hooks{}))
		if err != nil {
			t.Fatal(err)
		}
		server := httptest.NewServer(mux)
		answer, err := hook.Call(t.Context(), server.Client(), server.URL, hookItemInput{ID: "a-1"})
		if hooks && (err != nil || answer.Status != http.StatusOK || answer.Output.Body.Window != "a-1") {
			t.Errorf("the hook's own client call answered %+v, %v, want the hook's 200 at its twin", answer, err)
		}
		if !hooks && answer.Status != http.StatusNotFound {
			t.Errorf("without the flag the hook answered %d, want 404", answer.Status)
		}
		if answer, err := plain.Call(t.Context(), server.Client(), server.URL, windowInput{}); err != nil || answer.Status != http.StatusOK {
			t.Errorf("with the flag %t the operation that is no hook answered %+v, %v, want its 200", hooks, answer, err)
		}
		server.Close()
	}
}

func TestATestHookThatTakesInputNeedsAReader(t *testing.T) {
	t.Parallel()
	type queriedInput struct {
		Format string `query:"format"`
	}
	type bodiedInput struct{ Body boundBody }
	reader := func(*http.Request) (any, error) { return nil, nil }
	bare := Bind(hookOperation[windowInput]("/_test/bare"), func(context.Context, *windowInput) (*windowOutput, error) { return nil, nil }, Hooks{})
	queried := Bind(hookOperation[queriedInput]("/_test/queried"), func(context.Context, *queriedInput) (*windowOutput, error) { return nil, nil }, Hooks{})
	bodied := Bind(hookOperation[bodiedInput]("/_test/bodied"), func(context.Context, *bodiedInput) (*windowOutput, error) { return nil, nil }, Hooks{})
	for _, test := range []struct {
		name    string
		binding Binding
		refused bool
	}{
		{"no query and no body", bare, false},
		{"a query and no reader", queried, true},
		{"a body and no reader", bodied, true},
		{"a query and a reader", queried.WithInputReader(reader), false},
	} {
		_, err := composeHooks(t, true, test.binding)
		if refused := err != nil; refused != test.refused || refused && !strings.Contains(err.Error(), test.binding.Facts().Ref.Path) {
			t.Errorf("a hook with %s: the composition answered %v, want a refusal naming it: %t", test.name, err, test.refused)
		}
	}
}
