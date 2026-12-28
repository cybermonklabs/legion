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
	return Operation[windowInput, windowOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: path}, Policy: Policy{TestHook: true}}
}

func TestATestHookIsServedAtItsTwinUnderV2(t *testing.T) {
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
			t.Errorf("the decoder reads the request of the hook %s, which its own handler parses today", test.path)
		}
	}
}

// composeHooks composes bindings at /api/v2 for a server whose test-hooks flag is on or off.
func composeHooks(t *testing.T, hooks bool, bindings ...Binding) (*http.ServeMux, []OperationRef, error) {
	t.Helper()
	config := huma.DefaultConfig("routing test", "1")
	config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
	config.CreateHooks = nil
	layer := testLayer(nil, func(r *http.Request) *Request { return &Request{PathValue: r.PathValue, Version: 2} }, nil)
	layer.TestHooks = hooks
	mux := http.NewServeMux()
	served, err := Compose(humago.New(mux, config), 2, layer, bindings)
	return mux, served, err
}

func TestATestHookIsServedOnlyWithTheTestHooksFlag(t *testing.T) {
	hook := hookOperation("/artifacts/{id}/_test/window")
	answers := func(_ context.Context, in *windowInput) (*windowOutput, error) {
		output := &windowOutput{}
		output.Body.Window = in.Path("id")
		return output, nil
	}
	plain := windowOperation("/window", false)
	for _, hooks := range []bool{true, false} {
		mux, served, err := composeHooks(t, hooks, Bind(hook, answers, Hooks{}), Bind(plain, answers, Hooks{}))
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{true: 2, false: 1}[hooks]; len(served) != want {
			t.Errorf("with the flag %t the composition served %v, want %d operations", hooks, served, want)
		}
		server := httptest.NewServer(mux)
		answer, err := hook.Call(t.Context(), server.Client(), server.URL, []string{"a-1"}, nil, nil)
		if hooks && (err != nil || answer.Status != http.StatusOK || answer.Output.Body.Window != "a-1") {
			t.Errorf("the hook's own client call answered %+v, %v, want the hook's 200 at its twin", answer, err)
		}
		if !hooks && answer.Status != http.StatusNotFound {
			t.Errorf("without the flag the hook answered %d, want 404", answer.Status)
		}
		server.Close()
	}
}

func TestATestHookThatTakesInputNeedsAReader(t *testing.T) {
	handler := func(context.Context, *windowInput) (*windowOutput, error) { return &windowOutput{}, nil }
	reader := func(*http.Request) (any, error) { return nil, nil }
	bare, queried, bodied := hookOperation("/_test/bare"), hookOperation("/_test/queried"), hookOperation("/_test/bodied")
	queried.Query = versionQuery{}
	bodied.Body = RequestBody{Kind: BodyJSON, Type: boundBody{}}
	for _, test := range []struct {
		name    string
		binding Binding
		refused bool
	}{
		{"no query and no body", Bind(bare, handler, Hooks{}), false},
		{"a query and no reader", Bind(queried, handler, Hooks{}), true},
		{"a body and no reader", Bind(bodied, handler, Hooks{}), true},
		{"a query and a reader", Bind(queried, handler, Hooks{}).WithInputReader(reader), false},
	} {
		_, _, err := composeHooks(t, true, test.binding)
		if refused := err != nil; refused != test.refused || refused && !strings.Contains(err.Error(), test.binding.Facts().Ref.Path) {
			t.Errorf("a hook with %s: the composition answered %v, want a refusal naming it: %t", test.name, err, test.refused)
		}
	}
}
