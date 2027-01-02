package humaconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type thing struct {
	Name string `json:"name"`
}

type thingOutput struct {
	Body thing
}

type keptThing struct {
	Name string `json:"name" required:"true"`
}

type keptOutput struct {
	Kept string `header:"Kept"`
}

type mappedRefusal struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

func init() { SetErrors(mapError) }

func mapError(ctx huma.Context, status int, message string, errs ...error) huma.StatusError {
	for _, err := range errs {
		if err != nil {
			return routing.NewProblem(http.StatusServiceUnavailable, "MAPPED", err.Error(), mappedRefusal{Code: "MAPPED", Error: err.Error()}, http.Header{"Retry-After": {"3"}})
		}
	}
	return routing.NewProblem(status, "", message, nil, nil)
}

func newAPI(t *testing.T) (*http.ServeMux, huma.Config) {
	t.Helper()
	registry := huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)
	config := New(registry)
	if config.Components.Schemas != registry {
		t.Fatal("the configuration does not hold the registry it was given")
	}
	mux := http.NewServeMux()
	api := API(mux, config)
	huma.Register(api, huma.Operation{OperationID: "get-thing", Method: http.MethodGet, Path: "/things"},
		func(context.Context, *struct{}) (*thingOutput, error) {
			return &thingOutput{Body: thing{Name: "a & b <c>"}}, nil
		})
	huma.Register(api, huma.Operation{OperationID: "refuse-thing", Method: http.MethodGet, Path: "/refused"},
		func(context.Context, *struct{}) (*thingOutput, error) {
			return nil, routing.NewProblem(http.StatusNotFound, "NOT_FOUND", "no thing", mappedRefusal{Code: "NOT_FOUND", Error: "no thing"}, nil)
		})
	huma.Register(api, huma.Operation{OperationID: "take-thing", Method: http.MethodGet, Path: "/taken"},
		func(context.Context, *struct{}) (*thingOutput, error) {
			return nil, routing.NewProblem(http.StatusConflict, "TAKEN", "taken", mappedRefusal{Code: "TAKEN", Error: "taken"}, nil).In(refusalform.V2Problem)
		})
	huma.Register(api, huma.Operation{OperationID: "fail-thing", Method: http.MethodGet, Path: "/failed"},
		func(context.Context, *struct{}) (*thingOutput, error) { return nil, errors.New("the store is down") })
	huma.Register(api, huma.Operation{OperationID: "garble-thing", Method: http.MethodGet, Path: "/garbled"},
		func(context.Context, *struct{}) (*struct{ Body garbled }, error) {
			return &struct{ Body garbled }{}, nil
		})
	huma.Register(api, huma.Operation{OperationID: "keep-thing", Method: http.MethodPut, Path: "/kept"},
		func(_ context.Context, input *struct{ Body keptThing }) (*keptOutput, error) {
			return &keptOutput{Kept: input.Body.Name}, nil
		})
	return mux, config
}

type garbled struct{}

func (garbled) MarshalJSON() ([]byte, error) { return nil, errors.New("a garbled thing") }

func serve(mux *http.ServeMux, target string, header http.Header) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	for name, values := range header {
		request.Header[name] = values
	}
	answer := httptest.NewRecorder()
	mux.ServeHTTP(answer, request)
	return answer
}

func TestTheHumaConfigurationKeepsTheRules(t *testing.T) {
	mux, config := newAPI(t)

	t.Run("one JSON format under application/json", func(t *testing.T) {
		if keys := slices.Sorted(maps.Keys(config.Formats)); !slices.Equal(keys, []string{"application/json"}) {
			t.Fatalf("formats %q, want only application/json", keys)
		}
	})

	t.Run("Huma mounts no route of its own", func(t *testing.T) {
		for _, target := range []string{"/openapi.json", "/openapi.yaml", "/openapi-3.0.json", "/openapi-3.0.yaml", "/docs", "/schemas/Thing.json"} {
			if answer := serve(mux, target, nil); answer.Code != http.StatusNotFound {
				t.Errorf("GET %s answered %d, want the mux's 404", target, answer.Code)
			}
		}
	})

	t.Run("an answer is written as WriteJSON writes it", func(t *testing.T) {
		answer := serve(mux, "/things", nil)
		if answer.Code != http.StatusOK {
			t.Fatalf("status %d, want 200", answer.Code)
		}
		if got := answer.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type %q, want application/json", got)
		}
		for _, link := range answer.Header().Values("Link") {
			if strings.Contains(link, "describedBy") {
				t.Errorf("Link %q names a schema", link)
			}
		}
		if got, want := answer.Body.String(), `{"name":"a \u0026 b \u003cc\u003e"}`+"\n"; got != want {
			t.Errorf("body %q, want %q", got, want)
		}
	})

	t.Run("an unknown query key is not Huma's to refuse", func(t *testing.T) {
		if answer := serve(mux, "/things?unknown=1", nil); answer.Code != http.StatusOK {
			t.Fatalf("status %d, want 200", answer.Code)
		}
	})

	t.Run("an Accept of the problem type still answers application/json", func(t *testing.T) {
		answer := serve(mux, "/things", http.Header{"Accept": {"application/problem+json"}})
		if got := answer.Header().Get("Content-Type"); got != "application/json" {
			t.Fatalf("Content-Type %q, want application/json", got)
		}
	})

	t.Run("a returned problem is written as it is", func(t *testing.T) {
		answer := serve(mux, "/refused", nil)
		if answer.Code != http.StatusNotFound || answer.Body.String() != `{"code":"NOT_FOUND","error":"no thing"}`+"\n" {
			t.Fatalf("answer %d %q, want 404 with the problem's body", answer.Code, answer.Body.String())
		}
	})

	t.Run("a problem of the problem form states its type, whatever the request accepts", func(t *testing.T) {
		for _, accept := range []string{"", "json", "application/json"} {
			answer := serve(mux, "/taken", http.Header{"Accept": {accept}})
			if got := answer.Header().Get("Content-Type"); answer.Code != http.StatusConflict || got != "application/problem+json" || answer.Body.String() != `{"code":"TAKEN","error":"taken"}`+"\n" {
				t.Errorf("Accept %q: answer %d %s %q, want 409 application/problem+json with the problem's body", accept, answer.Code, got, answer.Body.String())
			}
			if got := serve(mux, "/things", http.Header{"Accept": {accept}}).Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("Accept %q: the answer states %q, want application/json", accept, got)
			}
		}
	})

	t.Run("any other error goes through the given constructor", func(t *testing.T) {
		answer := serve(mux, "/failed", nil)
		if answer.Code != http.StatusServiceUnavailable || answer.Body.String() != `{"code":"MAPPED","error":"the store is down"}`+"\n" {
			t.Fatalf("answer %d %q, want the constructor's 503", answer.Code, answer.Body.String())
		}
		if got := answer.Header().Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type %q, want application/json", got)
		}
	})

	t.Run("an answer that does not encode ends as WriteJSON's does", func(t *testing.T) {
		if answer := serve(mux, "/garbled", nil); answer.Code != http.StatusOK || answer.Body.Len() != 0 {
			t.Fatalf("answer %d %q, want the status that was sent and no body", answer.Code, answer.Body.String())
		}
	})

	t.Run("a body is read by ReadJSON, whatever its type says", func(t *testing.T) {
		for _, test := range []struct{ media, body, kept string }{
			{"application/merge-patch+json", `{"name":"a","unstated":1}`, "a"},
			{"text/plain", `{"name":"a"}`, "a"},
			{"application/json", `{"name":"a","name":"b"}`, ""},
			{"application/json", `{"Name":"a"}`, ""},
			{"application/json", `{}`, ""},
		} {
			request := httptest.NewRequest(http.MethodPut, "/kept", strings.NewReader(test.body))
			request.Header.Set("Content-Type", test.media)
			answer := httptest.NewRecorder()
			mux.ServeHTTP(answer, request)
			if kept := answer.Header().Get("Kept"); kept != test.kept || (answer.Code == http.StatusNoContent) != (test.kept != "") {
				t.Errorf("%s %s: answer %d, and the handler read %q, want %q", test.media, test.body, answer.Code, kept, test.kept)
			}
		}
	})

	t.Run("Huma's registration error is a problem", func(t *testing.T) {
		if _, ok := huma.NewError(0, "").(*routing.Problem); !ok {
			t.Fatalf("huma.NewError(0, \"\") = %T, want *routing.Problem", huma.NewError(0, ""))
		}
	})
}

type treeRow struct {
	Trees map[string]json.RawMessage `json:"trees"`
}

type treesOutput struct{ Body []treeRow }

type pieces struct {
	*httptest.ResponseRecorder
	largest int
}

func (answer *pieces) Write(part []byte) (int, error) {
	answer.largest = max(answer.largest, len(part))
	return answer.ResponseRecorder.Write(part)
}

// TestAnAnswerWithTreesGoesOutAsItIsEncodedAndNeverEndsAsAPart reads a list with display trees whole, in
// pieces of a few rows, and then one whose second tree is no JSON: its client reads a part and the error
// of a cut connection, and the request's line says why it ended.
func TestAnAnswerWithTreesGoesOutAsItIsEncodedAndNeverEndsAsAPart(t *testing.T) {
	tree := json.RawMessage(`{"type":"doc","text":"` + strings.Repeat("a & b ", 8<<10) + `"}`)
	row := func(tree json.RawMessage) treeRow { return treeRow{Trees: map[string]json.RawMessage{"body": tree}} }
	mux := http.NewServeMux()
	api := API(mux, New(huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)))
	for path, rows := range map[string][]treeRow{
		"/whole": slices.Repeat([]treeRow{row(tree)}, 32),
		"/cut":   {row(tree), row(json.RawMessage(`{"type":`)), row(tree)},
	} {
		huma.Register(api, huma.Operation{OperationID: "list-" + path[1:], Method: http.MethodGet, Path: path},
			func(context.Context, *struct{}) (*treesOutput, error) { return &treesOutput{Body: rows}, nil })
	}

	whole := &pieces{ResponseRecorder: httptest.NewRecorder()}
	mux.ServeHTTP(whole, httptest.NewRequest(http.MethodGet, "/whole", nil))
	var read []treeRow
	if err := json.Unmarshal(whole.Body.Bytes(), &read); err != nil || len(read) != 32 {
		t.Fatalf("the whole list holds %d rows (%v), want 32", len(read), err)
	}
	if whole.largest > 4*len(tree) {
		t.Errorf("the server wrote %d bytes of an answer of %d at once, want no more than some rows of %d", whole.largest, whole.Body.Len(), len(tree))
	}

	var lines bytes.Buffer
	server := httptest.NewServer(accesslog.HandlerOn("/cut", mux, nil, slog.New(slog.NewJSONHandler(&lines, nil)), nil))
	answer, err := server.Client().Get(server.URL + "/cut")
	if err != nil {
		t.Fatal(err)
	}
	part, err := io.ReadAll(answer.Body)
	_ = answer.Body.Close()
	server.Close()
	if answer.StatusCode != http.StatusOK || len(part) == 0 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("the client read status %d, %d bytes and %v, want 200, a part and %v", answer.StatusCode, len(part), err, io.ErrUnexpectedEOF)
	}
	if line := lines.String(); !strings.Contains(line, `"stream_end":"write"`) || !strings.Contains(line, `"aborted":true`) {
		t.Errorf("the request's line is %s, want it aborted, with the end of its stream", line)
	}
}

func panicOf(call func()) (said string) {
	defer func() { said, _ = recover().(string) }()
	call()
	return ""
}

func TestAnAPIWithNoErrorConstructorIsRefused(t *testing.T) {
	held := constructor
	constructor = nil
	defer func() { constructor = held }()
	if said := panicOf(func() { New(huma.NewMapRegistry("#/components/schemas/", huma.DefaultSchemaNamer)) }); !strings.Contains(said, "SetErrors") {
		t.Errorf("New with no error constructor set panicked %q, want the call that sets one named", said)
	}
}

func TestASecondErrorConstructorIsRefused(t *testing.T) {
	another := func(huma.Context, int, string, ...error) huma.StatusError {
		return routing.NewProblem(http.StatusTeapot, "", "another", nil, nil)
	}
	if said := panicOf(func() { SetErrors(another) }); !strings.Contains(said, "second") {
		t.Errorf("setting another constructor panicked %q, want it refused", said)
	}
	if status := huma.NewErrorWithContext(nil, http.StatusBadGateway, "down").GetStatus(); status != http.StatusBadGateway {
		t.Errorf("after the refused constructor Huma's answers %d, want the first one's 502", status)
	}
}
