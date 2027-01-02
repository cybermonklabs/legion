package routing

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

type layerMark struct{}

type generatedInput struct{}

type generatedOutput struct {
	Body struct {
		Marked string `json:"marked"`
	}
}

type recoveredTime struct{ Body time.Time }

func layeredChain(built *int, written *int) chainOf {
	return func(facts OperationFacts) func(http.Handler) http.Handler {
		*built++
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if facts.Policy.Scope == WriteScope("refused") {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusForbidden)
					io.WriteString(w, `{"code":"FORBIDDEN","error":"the layer refused"}`)
					return
				}
				w.Header().Set("X-Layer", facts.Module)
				next.ServeHTTP(countingWriter{ResponseWriter: w, written: written}, r.WithContext(context.WithValue(r.Context(), layerMark{}, "chain")))
			})
		}
	}
}

type countingWriter struct {
	http.ResponseWriter
	written *int
}

func (w countingWriter) Write(b []byte) (int, error) {
	*w.written += len(b)
	return w.ResponseWriter.Write(b)
}

func TestThePolicyLayerRunsTheChainAroundTheHandler(t *testing.T) {
	set := NewSet("scratch", Policy{})
	typed := Declare(set, boundOperation("/typed"))
	refused := Declare(set, Operation[BoundInput, boundOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/refused"}, Policy: Policy{Scope: WriteScope("refused")}})
	generated := Declare(set, Generated(Operation[generatedInput, generatedOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/generated"}}))
	reached := map[string]bool{}
	bindings := []Binding{
		Bind(typed, func(ctx context.Context, in *BoundInput) (*boundOutput, error) {
			reached["typed"] = true
			mark, _ := ctx.Value(layerMark{}).(string)
			return &boundOutput{Status: http.StatusOK, Body: boundAnswer{Title: mark + " & " + in.Body.Title}}, nil
		}, Hooks{}),

		Bind(refused, func(context.Context, *BoundInput) (*boundOutput, error) {
			reached["refused"] = true
			return &boundOutput{}, nil
		}, Hooks{}),

		BindHandler(generated, func(w http.ResponseWriter, r *http.Request) {
			reached["generated"] = true
			mark, _ := r.Context().Value(layerMark{}).(string)
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"marked": mark})
		}, Hooks{}),
	}
	built, written := 0, 0
	server := serve(t, layeredChain(&built, &written), func(*http.Request) *Request {
		return &Request{Body: boundBody{Title: "body"}, Version: 2}
	}, bindings...)
	if built != 6 {
		t.Errorf("the composition built the chain %d times, want once for each of the 3 operations at each of the 2 versions", built)
	}

	status, header, body := send(t, http.MethodPost, server.URL+"/api/v2/typed", http.Header{"Accept": {"application/x-other"}})
	if status != http.StatusOK || header.Get("X-Layer") != "scratch" || header.Get("Content-Type") != "application/json" ||
		!strings.Contains(string(body), `"title":"chain & body"`) {
		t.Errorf("the typed operation answered %d %v: %s, want 200 JSON through the chain, its mark on the handler's context", status, header, body)
	}
	if written != len(body) {
		t.Errorf("the chain's writer passed %d bytes, and the answer holds %d: Huma did not write through the chain's writer", written, len(body))
	}

	status, _, body = send(t, http.MethodPost, server.URL+"/api/v2/refused", nil)
	if status != http.StatusForbidden || reached["refused"] || !strings.Contains(string(body), "the layer refused") {
		t.Errorf("the refused operation answered %d: %s (handler reached %t), want the layer's 403 before the handler", status, body, reached["refused"])
	}

	status, header, body = send(t, http.MethodPost, server.URL+"/api/v2/generated", nil)
	if status != http.StatusOK || header.Get("X-Layer") != "scratch" || strings.TrimSpace(string(body)) != `{"marked":"chain"}` {
		t.Errorf("the generated operation answered %d %v: %s, want its own handler's answer with the chain's context", status, header, body)
	}
	for _, name := range []string{"typed", "generated"} {
		if !reached[name] {
			t.Errorf("the %s handler was not reached", name)
		}
	}
}

func TestTheCompositionRefusesABindingThatCannotServeItsOperation(t *testing.T) {
	set := NewSet("scratch", Policy{})
	generated := Declare(set, Generated(Operation[BoundInput, boundOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/generated"}}))
	typed := Declare(set, Operation[generatedInput, generatedOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/typed"}})
	scoped := Declare(set, Operation[BoundInput, boundOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/scoped"}})
	silent := Declare(set, Operation[BoundInput, struct{}]{Huma: huma.Operation{Method: http.MethodPost, Path: "/silent"}})
	raw := Declare(set, Operation[BoundInput, Raw]{Huma: huma.Operation{Method: http.MethodPost, Path: "/raw"}})
	word := Declare(set, Operation[BoundInput, recoveredPaint]{Huma: huma.Operation{Method: http.MethodPost, Path: "/word"}})
	hour := Declare(set, Operation[BoundInput, recoveredTime]{Huma: huma.Operation{Method: http.MethodPost, Path: "/hour"}})
	keyless := Declare(set, Operation[BoundInput, boundOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/keyless"}, Policy: Policy{NoRequestKey: true}})
	read := Declare(set, Operation[generatedInput, boundOutput]{Huma: huma.Operation{Method: http.MethodGet, Path: "/read"}})
	resuming := Declare(set, Operation[BoundInput, boundOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/resuming"}, Policy: Policy{Resumes: true}})
	fit := Declare(set, boundOperation("/fit"))
	handler := func(context.Context, *BoundInput) (*boundOutput, error) { return nil, nil }
	lookup := func(context.Context, PathValues) (string, bool, error) { return "", false, nil }
	every := func(OperationFacts) HookNeeds { return HookNeeds{Project: true, DocumentOwner: true, ID: true} }
	all := Hooks{Project: lookup, DocumentOwner: lookup, ID: func(context.Context, any, PathValues, string, string) (string, error) { return "", nil }}
	judged := func(replays Replays) Binding {
		hooks := all
		hooks.Recovery = Recover(func(context.Context, *Request, keptPoint) (*boundOutput, error) { return nil, nil }, replays)
		hooks.AuthorizeStoredSuccess = func(context.Context, *Request, []byte) ([]byte, error) { return nil, nil }
		return Bind(scoped, handler, hooks)
	}
	withheld := func(replays Replays) Binding {
		hooks := all
		hooks.Recovery = Recover(recoverNothing[boundOutput], replays)
		hooks.WithholdsStoredSuccess = func(context.Context, *Request, []byte) (bool, error) { return false, nil }
		return Bind(scoped, handler, hooks)
	}
	cases := []struct {
		name    string
		binding Binding
		needs   func(OperationFacts) HookNeeds
		names   string
	}{
		{"a typed binding of a generated operation", Bind(generated, handler, Hooks{}), nil, "POST /generated"},
		{"a generated binding of a typed operation", BindHandler(typed, func(http.ResponseWriter, *http.Request) {}, Hooks{}), nil, "POST /typed"},
		{"a policy that reads the project with no Project hook", Bind(scoped, handler, Hooks{DocumentOwner: lookup, ID: all.ID}), every, "the Project hook"},
		{"a policy that reads the document's owner with no DocumentOwner hook", Bind(scoped, handler, Hooks{Project: lookup, ID: all.ID}), every, "the DocumentOwner hook"},
		{"a policy that resolves an ID with no ID hook", Bind(scoped, handler, Hooks{Project: lookup, DocumentOwner: lookup}), every, "the ID hook"},
		{"a Recovery of lost answers beside a judge of the kept one", judged(ReplaysLost), nil, "a Recovery and AuthorizeStoredSuccess"},
		{"a Recovery that merges the kept answer beside its judge", judged(ReplaysMerged), nil, "a Recovery and AuthorizeStoredSuccess"},
		{"a Recovery of lost answers beside a hook that withholds the kept one", withheld(ReplaysLost), nil, "a Recovery and WithholdsStoredSuccess"},
		{"a Recovery that merges the kept answer beside a hook that withholds it", withheld(ReplaysMerged), nil, "a Recovery and WithholdsStoredSuccess"},
		{"a Recovery of another operation's answer", Bind(scoped, handler, Hooks{
			Recovery: Recover(recoverNothing[generatedOutput], ReplaysEach),
		}), nil, "routing.generatedOutput"},
		{"a Recovery of an operation with no JSON", Bind(silent, func(context.Context, *BoundInput) (*struct{}, error) { return nil, nil }, Hooks{
			Recovery: Recover(recoverNothing[struct{}], ReplaysEach),
		}), nil, "no JSON"},
		{"a Recovery of an operation that answers bytes", Bind(raw, func(context.Context, *BoundInput) (*Raw, error) { return nil, nil }, Hooks{
			Recovery: Recover(recoverNothing[Raw], ReplaysEach),
		}), nil, "no JSON"},
		{"a Recovery that merges into a word", Bind(word, func(context.Context, *BoundInput) (*recoveredPaint, error) { return nil, nil }, Hooks{
			Recovery: Recover(recoverNothing[recoveredPaint], ReplaysMerged),
		}), nil, "no JSON object"},
		{"a Recovery that merges into a time", Bind(hour, func(context.Context, *BoundInput) (*recoveredTime, error) { return nil, nil }, Hooks{
			Recovery: Recover(recoverNothing[recoveredTime], ReplaysMerged),
		}), nil, "no JSON object"},
		{"a Recovery of a write that takes no key", Bind(keyless, handler, Hooks{Recovery: Recover(recoverNothing[boundOutput], ReplaysEach)}), nil, "no Idempotency-Key"},
		{"a Recovery of a read", Bind(read, func(context.Context, *generatedInput) (*boundOutput, error) { return nil, nil }, Hooks{
			Recovery: Recover(recoverNothing[boundOutput], ReplaysEach),
		}), nil, "no Idempotency-Key"},
		{"a Recovery of lost answers of a write that resumes", Bind(resuming, handler, Hooks{Recovery: Recover(recoverNothing[boundOutput], ReplaysLost)}), nil, "Resumes"},
		{"a Recovery that merges the kept answer of a write that resumes", Bind(resuming, handler, Hooks{Recovery: Recover(recoverNothing[boundOutput], ReplaysMerged)}), nil, "Resumes"},
		{"a Recovery that does not say which repeats it answers", Bind(scoped, handler, Hooks{Recovery: Recover(recoverNothing[boundOutput], 0)}), nil, "no Replays"},
		{"a Recovery with a value after the last", Bind(scoped, handler, Hooks{Recovery: Recover(recoverNothing[boundOutput], ReplaysMerged+1)}), nil, "no Replays"},
		{"a Recovery with no replay", Bind(scoped, handler, Hooks{Recovery: Recover[keptPoint, boundOutput](nil, ReplaysEach)}), nil, "no replay"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			config := huma.DefaultConfig("routing test", "1")
			config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
			layer := testLayer(nil, func(*http.Request) *Request { return &Request{} }, c.needs)
			mux := http.NewServeMux()
			err := Compose(humago.New(mux, config), layer, served([]Binding{Bind(fit, handler, all), c.binding}))
			if err == nil || !strings.Contains(err.Error(), c.names) || !strings.Contains(err.Error(), c.binding.Facts().Ref.Path) ||
				!strings.Contains(err.Error(), "scratch") {
				t.Errorf("the composition answered %v, want a refusal naming %s, the route and its module", err, c.names)
			}
			if _, served := mux.Handler(httptest.NewRequest(http.MethodPost, "/api/v2/fit", nil)); served != "" {
				t.Errorf("the refused composition serves %s, want no operation of it", served)
			}
		})
	}
	recovered := all
	recovered.Recovery = Recover(recoverNothing[boundOutput], ReplaysMerged)
	for name, binding := range map[string]Binding{
		"a binding with every hook its policy reads":                     Bind(scoped, handler, all),
		"a typed binding with a Recovery":                                Bind(scoped, handler, recovered),
		"a binding of generated code with a Recovery":                    BindHandler(generated, func(http.ResponseWriter, *http.Request) {}, recovered),
		"a Recovery of each repeat beside a judge of the answer it kept": judged(ReplaysEach),
		"a Recovery of each repeat beside a hook that withholds it":      withheld(ReplaysEach),
		"a Recovery of a word, which adds nothing": Bind(word, func(context.Context, *BoundInput) (*recoveredPaint, error) { return nil, nil }, Hooks{
			Project: lookup, DocumentOwner: lookup, ID: all.ID, Recovery: Recover(recoverNothing[recoveredPaint], ReplaysEach),
		}),
	} {
		t.Run(name, func(t *testing.T) {
			config := huma.DefaultConfig("routing test", "1")
			config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
			layer := testLayer(nil, func(*http.Request) *Request { return &Request{} }, every)
			if err := Compose(humago.New(http.NewServeMux(), config), layer, served([]Binding{binding})); err != nil {
				t.Error(err)
			}
		})
	}
}
