package routing_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// DecodedFilters is exported, as the filters that an input embeds have to be.
type DecodedFilters struct {
	Limit   int                      `query:"limit" minimum:"0" maximum:"200" default:"50"`
	Offset  int                      `query:"offset" minimum:"0" default:"0"`
	Project []string                 `query:"project,explode"`
	Include []string                 `query:"include" enum:"one,two"`
	Owner   routing.Optional[string] `query:"owner"`
	Least   int                      `query:"least" minimum:"1" default:"7"`
}

type decodedListInput struct {
	routing.Chain
	DecodedFilters
}

type decodedNote struct {
	Text string `json:"text"`
}

type decodedDelete struct {
	routing.Chain
	ID   string `path:"id"`
	Body *decodedNote
}

type decodedOutput struct{ Body map[string]any }

// decoded serves one operation as an address of today does: the query compiled from the input's own
// tags and read by the server's decoder, and the body by encoding/json.
func decoded[I any](t *testing.T, method, path string, h func(context.Context, *I) (*decodedOutput, error)) (http.Handler, routing.OperationFacts) {
	t.Helper()
	op := routing.DeclarePlain(routing.NewSet("decoded", routing.Policy{}), routing.Operation[I, decodedOutput]{
		Huma: huma.Operation{Method: method, Path: path}, Policy: routing.Policy{List: routing.ListBounds{Default: 50, Max: 200}},
	})
	facts := op.Facts()
	schema := routing.QuerySchema{Type: reflect.TypeFor[struct{}]()}
	if facts.Query != nil {
		var err error
		if schema, err = routing.CompileQuery(reflect.TypeOf(facts.Query)); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	layer := routing.Layer{
		Needs: func(routing.OperationFacts) routing.HookNeeds { return routing.HookNeeds{} },
		Chain: func(routing.OperationFacts) func(http.Handler) http.Handler {
			return func(h http.Handler) http.Handler { return h }
		},
		Request: func(r *http.Request) *routing.Request {
			query, given := reflect.New(schema.Type).Elem(), url.Values{}
			given, _ = url.ParseQuery(r.URL.RawQuery)
			for _, field := range schema.Fields {
				values, present := given[field.Key]
				if _, refusal := field.Decode(values, present, query.FieldByIndex(field.Index), facts.Policy.List); refusal != nil {
					t.Errorf("%s: %s", field.Key, refusal.Message)
				}
			}
			request := &routing.Request{Query: query.Interface(), PathValue: r.PathValue, Headers: r.Header}
			if raw, _ := io.ReadAll(r.Body); len(raw) > 0 {
				body := reflect.New(reflect.TypeOf(facts.Body.Type))
				if err := json.Unmarshal(raw, body.Interface()); err != nil {
					t.Error(err)
				}
				request.Body = body.Elem().Interface()
			}
			return request
		},
	}
	api := humaconfig.API(mux, humaconfig.New(routing.NewRegistry(nil)))
	if err := routing.Compose(api, layer, []routing.Binding{routing.BindDecoded(op, h, routing.Hooks{})}); err != nil {
		t.Fatal(err)
	}
	return mux, facts
}

func answerOf(t *testing.T, server http.Handler, method, path, body string, header http.Header) string {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	maps.Copy(request.Header, header)
	recorder := httptest.NewRecorder()
	server.ServeHTTP(recorder, request)
	return fmt.Sprintf("%d %s", recorder.Code, strings.TrimSpace(recorder.Body.String()))
}

// TestTodaysDecoderFillsAnEmbeddedQuery: an input states its lists, its limit and its optional
// parameters with Huma's tags alone, and the decoder that serves today's addresses reads each as it
// reads it now.
func TestTodaysDecoderFillsAnEmbeddedQuery(t *testing.T) {
	server, _ := decoded(t, http.MethodGet, "/things", func(_ context.Context, in *decodedListInput) (*decodedOutput, error) {
		return &decodedOutput{map[string]any{
			"limit": in.Limit, "offset": in.Offset, "project": in.Project, "include": in.Include,
			"owner": in.DecodedFilters.Owner.Value, "owned": in.DecodedFilters.Owner.Set, "least": in.Least, "trees": in.Header("Dispatch-Trees"),
		}}, nil
	})
	for _, test := range []struct{ query, want string }{
		{"", `200 {"include":null,"least":7,"limit":50,"offset":0,"owned":false,"owner":"","project":null,"trees":"1"}`},
		{
			"?limit=3&offset=4&project=A,B&project=C&include=one,two&owner=&least=9",
			`200 {"include":["one","two"],"least":9,"limit":3,"offset":4,"owned":true,"owner":"","project":["A,B","C"],"trees":"1"}`,
		},
	} {
		if got := answerOf(t, server, http.MethodGet, "/api/v2/things"+test.query, "", http.Header{"Dispatch-Trees": {"1"}}); got != test.want {
			t.Errorf("%q answers %s, want %s", test.query, got, test.want)
		}
	}
}

// TestABodyThatIsAPointerCanBeLeftOut: the declaration says so to the chain, and the handler gets nil
// where the request has none.
func TestABodyThatIsAPointerCanBeLeftOut(t *testing.T) {
	server, facts := decoded(t, http.MethodDelete, "/things/{id}", func(_ context.Context, in *decodedDelete) (*decodedOutput, error) {
		answer := map[string]any{"id": in.ID}
		if in.Body != nil {
			answer["text"] = in.Body.Text
		}
		return &decodedOutput{answer}, nil
	})
	if !facts.Body.Optional || facts.Body.Type != (decodedNote{}) {
		t.Errorf("the declaration has the body %#v, want an optional decodedNote", facts.Body)
	}
	for body, want := range map[string]string{"": `200 {"id":"a"}`, `{"text":"why"}`: `200 {"id":"a","text":"why"}`} {
		if got := answerOf(t, server, http.MethodDelete, "/api/v2/things/a", body, nil); got != want {
			t.Errorf("the body %q answers %s, want %s", body, got, want)
		}
	}
}
