package routing

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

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

// layeredChain is a chain as api builds one: it refuses an operation whose policy says so before
// any handler, marks the context, and counts the bytes its writer passes on.
func layeredChain(built *int, written *int) func(OperationFacts) func(http.Handler) http.Handler {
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
	refused := Declare(set, Operation[boundInput, boundOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/refused"}, Policy: Policy{Scope: WriteScope("refused")}, Query: boundQuery{}})
	generated := Declare(set, Generated(Operation[generatedInput, generatedOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/generated"}}))
	reached := map[string]bool{}
	bindings := []Binding{
		Bind(typed, func(ctx context.Context, in *boundInput) (*boundOutput, error) {
			reached["typed"] = true
			mark, _ := ctx.Value(layerMark{}).(string)
			return &boundOutput{Status: http.StatusOK, Body: boundAnswer{Title: mark + " & " + in.Body().Title}}, nil
		}),
		Bind(refused, func(context.Context, *boundInput) (*boundOutput, error) {
			reached["refused"] = true
			return &boundOutput{}, nil
		}),
		BindHandler(generated, func(w http.ResponseWriter, r *http.Request) {
			reached["generated"] = true
			mark, _ := r.Context().Value(layerMark{}).(string)
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"marked": mark})
		}),
	}
	built, written := 0, 0
	server := serve(t, 2, layeredChain(&built, &written), func(*http.Request) *Request {
		return &Request{Body: boundBody{Title: "body"}, Version: 2}
	}, bindings...)
	if built != 3 {
		t.Errorf("the composition built the chain %d times, want once for each of the 3 registrations", built)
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
		t.Errorf("the generated operation answered %d %v: %s, want today's handler with the chain's context", status, header, body)
	}
	for _, name := range []string{"typed", "generated"} {
		if !reached[name] {
			t.Errorf("the %s handler was not reached", name)
		}
	}
}

func TestTheCompositionRefusesABindingOfAnotherForm(t *testing.T) {
	set := NewSet("scratch", Policy{})
	generated := Declare(set, Generated(Operation[boundInput, boundOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/generated"}}))
	typed := Declare(set, Operation[generatedInput, generatedOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/typed"}})
	cases := []struct {
		name    string
		binding Binding
		names   string
	}{
		{"a typed binding of a generated operation", Bind(generated, func(context.Context, *boundInput) (*boundOutput, error) { return nil, nil }), "POST /generated"},
		{"a generated binding of a typed operation", BindHandler(typed, func(http.ResponseWriter, *http.Request) {}), "POST /typed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			config := huma.DefaultConfig("routing test", "1")
			config.OpenAPIPath, config.DocsPath, config.SchemasPath = "", "", ""
			layer := Layer{
				Chain: func(OperationFacts) func(http.Handler) http.Handler {
					return func(h http.Handler) http.Handler { return h }
				},
				Request: func(*http.Request, OperationFacts) *Request { return &Request{} },
			}
			served, err := Compose(humago.New(http.NewServeMux(), config), 2, layer, []Binding{c.binding})
			if err == nil || !strings.Contains(err.Error(), c.names) || !strings.Contains(err.Error(), "scratch") || served != nil {
				t.Errorf("the composition answered %v, %v, want a refusal naming %s and its module before it serves anything", served, err, c.names)
			}
		})
	}
}
