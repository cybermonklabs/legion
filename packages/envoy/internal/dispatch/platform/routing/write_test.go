package routing

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type answeringWriter struct {
	http.ResponseWriter
	status int
	body   any
}

func (w *answeringWriter) WriteJSON(status int, body any) { w.status, w.body = status, body }

func TestAJSONAnswerIsWrittenInTheServersOneForm(t *testing.T) {
	answer := httptest.NewRecorder()
	WriteJSON(answer, http.StatusCreated, map[string]string{"title": "a <b> & c"})
	if answer.Code != http.StatusCreated || answer.Header().Get("Content-Type") != "application/json" ||
		answer.Body.String() != `{"title":"a \u003cb\u003e \u0026 c"}`+"\n" {
		t.Errorf("WriteJSON answered %d %v %q, want 201 application/json, HTML escaped and one line", answer.Code, answer.Header(), answer.Body)
	}

	under := httptest.NewRecorder()
	layered := &answeringWriter{ResponseWriter: under}
	WriteJSON(layered, http.StatusOK, "the body")
	if layered.status != http.StatusOK || layered.body != "the body" || under.Body.Len() != 0 {
		t.Errorf("WriteJSON gave a writer that answers JSON itself %d %v and wrote %q under it, want the answer handed over whole",
			layered.status, layered.body, under.Body)
	}
}

func TestAHandlersErrorIsAnsweredByTheServersErrorWriter(t *testing.T) {
	refused := errors.New("the store is gone")
	request := httptest.NewRequest(http.MethodGet, "/api/v1/things", nil)
	request = request.WithContext(WithRequest(request.Context(), &Request{
		ErrorWriter: func(w http.ResponseWriter, r *http.Request, err error) {
			if !errors.Is(err, refused) || r.URL.Path != "/api/v1/things" {
				t.Errorf("the writer was given %v for %s, want the handler's error and request", err, r.URL.Path)
			}
			w.WriteHeader(http.StatusTeapot)
		},
	}))
	answer := httptest.NewRecorder()
	WriteError(answer, request, refused)
	if answer.Code != http.StatusTeapot {
		t.Errorf("WriteError answered %d, want the status the server's writer wrote", answer.Code)
	}
}

func TestAnErrorWrittenOutsideTheServersChainNamesItsRequest(t *testing.T) {
	defer func() {
		said, _ := recover().(string)
		if !strings.Contains(said, "GET /api/v1/things") || !strings.Contains(said, "the store is gone") {
			t.Errorf("WriteError of a request with no request value panicked %q, want the request and the error named", said)
		}
	}()
	WriteError(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v1/things", nil), errors.New("the store is gone"))
}

func TestAGeneratedOperationsHandlerAnswersThroughTheRequestValue(t *testing.T) {
	generated := Generated(Operation[generatedInput, generatedOutput]{Huma: huma.Operation{Method: http.MethodPost, Path: "/generated"}})
	binding := BindHandler(generated, func(w http.ResponseWriter, r *http.Request) {
		request, ok := RequestOf(r.Context())
		if !ok {
			WriteJSON(w, http.StatusInternalServerError, "no request value")
			return
		}
		actor, _, err := request.Callers.Optional()
		if err != nil {
			WriteError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, actor)
	}, Hooks{})
	for _, test := range []struct {
		name   string
		err    error
		status int
		body   string
	}{
		{"a resolved caller", nil, http.StatusOK, `"ada"` + "\n"},
		{"a refused caller", errors.New("no identity"), http.StatusUnauthorized, `"refused: no identity"` + "\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := serve(t, 2, nil, func(*http.Request) *Request {
				return &Request{
					Callers: NewCallers(func() (any, bool, error) { return "ada", true, test.err }, nil, nil),
					ErrorWriter: func(w http.ResponseWriter, _ *http.Request, err error) {
						WriteJSON(w, http.StatusUnauthorized, "refused: "+err.Error())
					},
				}
			}, binding)
			status, _, body := send(t, http.MethodPost, server.URL+"/api/v2/generated", nil)
			if status != test.status || string(body) != test.body {
				t.Errorf("the generated handler answered %d %q, want %d %q", status, body, test.status, test.body)
			}
		})
	}
}
