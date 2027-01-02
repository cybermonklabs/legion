package routing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestAHandlersErrorIsAnsweredByTheServersErrorWriter(t *testing.T) {
	t.Parallel()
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

// A mount that skips the server's chain leaves a handler no mapping to answer an error with. The
// answer is then the server's plain 500, which both versions name alike, and the log says where it
// was written and what kind of error it hides, not its text, which can hold a document's.
func TestAnErrorWithNoMappingAnswersAPlain500(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]func(context.Context) context.Context{
		"no request value":                         func(ctx context.Context) context.Context { return ctx },
		"a request value that has no error writer": func(ctx context.Context) context.Context { return WithRequest(ctx, &Request{Version: 1}) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if panicked := recover(); panicked != nil {
					t.Errorf("WriteError panicked: %v", panicked)
				}
			}()
			logged := &logtest.Buffer{}
			logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
			request := httptest.NewRequest(http.MethodGet, "/api/v1/things", nil)
			answer := httptest.NewRecorder()
			_, file, line, _ := runtime.Caller(0)
			WriteError(answer, request.WithContext(held(request.Context())), &http.MaxBytesError{Limit: 7})
			if answer.Code != http.StatusInternalServerError || answer.Header().Get("Content-Type") != "application/json" ||
				answer.Body.String() != `{"code":"INTERNAL","error":"internal server error"}`+"\n" {
				t.Errorf("WriteError answered %d %v %q, want the server's plain 500", answer.Code, answer.Header(), answer.Body)
			}
			lines := logtest.JSONLines(t, logged.String())
			if len(lines) != 1 {
				t.Fatalf("WriteError logged %q, want one line", logged)
			}
			site, _ := lines[0]["site"].(string)
			if want := fmt.Sprintf("%s:%d", filepath.Base(file), line+1); lines[0]["level"] != "ERROR" ||
				filepath.Base(site) != want || lines[0]["error_type"] != "*http.MaxBytesError" {
				t.Errorf("WriteError logged %v, want an ERROR line at %s of a *http.MaxBytesError", lines[0], want)
			}
			if strings.Contains(logged.String(), "too large") {
				t.Errorf("WriteError logged the error's text: %s", logged)
			}
		})
	}
}

func TestATypedHandlersErrorWithNoMappingIsAPlain500(t *testing.T) {
	t.Parallel()
	for name, ctx := range map[string]context.Context{
		"no request value":                    t.Context(),
		"a request value that has no mapping": WithRequest(t.Context(), &Request{Version: 2}),
	} {
		t.Run(name, func(t *testing.T) {
			logged := &logtest.Buffer{}
			logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
			problem := ProblemFor(ctx, "getApiV2Things", &http.MaxBytesError{Limit: 7})
			if body := (refusalform.ErrorBody{Code: "INTERNAL", Error: "internal server error"}); problem.GetStatus() != http.StatusInternalServerError ||
				problem.Code() != body.Code || problem.Body() != body {
				t.Errorf("ProblemFor answered %d %v, want the server's plain 500", problem.GetStatus(), problem.Body())
			}
			lines := logtest.JSONLines(t, logged.String())
			if len(lines) != 1 || lines[0]["level"] != "ERROR" || lines[0]["site"] != "getApiV2Things" || lines[0]["error_type"] != "*http.MaxBytesError" {
				t.Errorf("ProblemFor logged %v, want one ERROR line that names the operation and the error's type", lines)
			}
			if strings.Contains(logged.String(), "too large") {
				t.Errorf("ProblemFor logged the error's text: %s", logged)
			}
		})
	}
}

func TestAnErrorOutsideARequestIsItsOwnStatusAndMessage(t *testing.T) {
	t.Parallel()
	refusal := ErrorOf(nil, http.StatusBadRequest, "the operation states no answer")
	if refusal.GetStatus() != http.StatusBadRequest || refusal.Error() != "the operation states no answer" {
		t.Errorf("an error with no request is %d %q, want the status and the message given", refusal.GetStatus(), refusal.Error())
	}
}

func TestAGeneratedOperationsHandlerAnswersThroughTheRequestValue(t *testing.T) {
	t.Parallel()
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
			server := serve(t, nil, func(*http.Request) *Request {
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
