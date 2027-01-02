//go:build testhooks

package draftstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type mix struct {
	Name     string   `json:"name"`
	Pigments []string `json:"pigments"`
}

type readMixInput struct {
	Name string `path:"name"`
}

type flushMarks struct {
	*httptest.ResponseRecorder
	at []int
}

func (w *flushMarks) Flush() {
	w.at = append(w.at, w.Body.Len())
	w.ResponseRecorder.Flush()
}

// TestAnOperationAnswersADraftAsAHandlerDoes: one operation that answers the draft's stream or JSON
// (routing.JSONOrEvents) writes the headers and the bytes that a handler with Asked and Serve writes, and
// flushes at the same places, for a stream that ends and for one that breaks off.
func TestAnOperationAnswersADraftAsAHandlerDoes(t *testing.T) {
	t.Parallel()
	follow := func(w http.ResponseWriter, r *http.Request, of mix) {
		fake := clocktest.New(time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC))
		fake.MoveAtEachArm(t)
		reads := 0
		draftstream.Serve(w, r, draftstream.Options{Poll: draftstream.Poll, Bound: time.Minute, Clock: fake}, func(context.Context) (json.RawMessage, bool, error) {
			reads++
			switch {
			case reads > 1 && of.Name == "spoiled":
				return nil, false, errors.New("the mix is spoiled")
			case reads > len(of.Pigments):
				return nil, true, nil
			}
			draft, err := json.Marshal(of.Pigments[:reads])
			return draft, false, err
		})
	}
	mixOf := func(name string) mix { return mix{Name: name, Pigments: []string{"red & <blue>", "white"}} }

	mux := http.NewServeMux()
	mux.HandleFunc("GET /handler/{name}", func(w http.ResponseWriter, r *http.Request) {
		if of := mixOf(r.PathValue("name")); draftstream.Asked(w, r) {
			follow(w, r, of)
		} else {
			routing.WriteJSON(w, http.StatusOK, of)
		}
	})
	config := huma.DefaultConfig("draftstream test", "1")
	config.OpenAPIPath, config.DocsPath, config.SchemasPath, config.CreateHooks = "", "", "", nil
	mixed := func(path string, versions routing.Versions) routing.Binding {
		return routing.Bind(routing.Operation[readMixInput, routing.JSONOrEvents[mix]]{
			Huma: huma.Operation{Method: http.MethodGet, Path: path}, Policy: routing.Policy{Versions: versions},
		}, func(ctx context.Context, in *readMixInput) (*routing.JSONOrEvents[mix], error) {
			of := mixOf(in.Name)
			if !routing.AsksEvents(ctx) {
				return routing.AsJSON(of), nil
			}
			return routing.AsEvents[mix](func(w http.ResponseWriter, r *http.Request) { follow(w, r, of) }), nil
		}, routing.Hooks{})
	}
	if err := routing.Compose(humago.New(mux, config), routing.Layer{
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler { return next }
		},
		Request: func(r *http.Request) *routing.Request {
			return &routing.Request{PathValue: r.PathValue, Headers: r.Header, Version: 2}
		},
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
	}, []routing.Binding{mixed("/huma/{name}", routing.OnlyV2), mixed("/decoded/{name}", routing.OnlyV1)}); err != nil {
		t.Fatal(err)
	}

	ask := func(path, accept string) *flushMarks {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Accept", accept)
		answer := &flushMarks{ResponseRecorder: httptest.NewRecorder()}
		mux.ServeHTTP(answer, request)
		return answer
	}
	for _, test := range []struct {
		name, accept, body string
		flushed            []int
	}{
		{"dusk", "*/*", `{"name":"dusk","pigments":["red \u0026 \u003cblue\u003e","white"]}` + "\n", nil},
		{"dusk", draftstream.MediaType, "event: draft\ndata: [\"red \\u0026 \\u003cblue\\u003e\"]\n\nevent: draft\ndata: [\"red \\u0026 \\u003cblue\\u003e\",\"white\"]\n\nevent: end\ndata: {}\n\n", []int{0, 52, 112, 133}},
		{"spoiled", draftstream.MediaType, "event: draft\ndata: [\"red \\u0026 \\u003cblue\\u003e\"]\n\n", []int{0, 52}},
	} {
		handler := ask("/handler/"+test.name, test.accept)
		if handler.Code != http.StatusOK || handler.Body.String() != test.body || !slices.Equal(handler.at, test.flushed) {
			t.Errorf("the handler answers %s, asked for %s, with %d %q flushed at %v, want %q at %v", test.name, test.accept, handler.Code, handler.Body, handler.at, test.body, test.flushed)
		}
		for _, operation := range []string{"/api/v2/huma/", "/api/v1/decoded/"} {
			got := ask(operation+test.name, test.accept)
			if got.Code != handler.Code || got.Body.String() != handler.Body.String() || !slices.Equal(got.at, handler.at) || !reflect.DeepEqual(got.Header(), handler.Header()) {
				t.Errorf("%s%s, asked for %s, answers %d %v %q flushed at %v, and the handler %d %v %q flushed at %v",
					operation, test.name, test.accept, got.Code, got.Header(), got.Body, got.at, handler.Code, handler.Header(), handler.Body, handler.at)
			}
		}
	}
}
