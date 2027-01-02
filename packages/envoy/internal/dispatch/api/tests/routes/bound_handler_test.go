//go:build testhooks

package routes_test

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func servedWith(t *testing.T, server *api.ServerForTest, name string, handler http.HandlerFunc) http.Handler {
	t.Helper()
	for _, route := range api.ServerRoutesForTest(server) {
		if route.Method+" "+route.Pattern == name {
			route.Handler = handler
			mux := http.NewServeMux()
			mux.HandleFunc(name, api.ServerRouteHandlerForTest(server, route))
			return mux
		}
	}
	t.Fatalf("the table holds no row %s", name)
	return nil
}

func servedByModule(t *testing.T, server *api.ServerForTest, name string, handler http.HandlerFunc) http.Handler {
	t.Helper()
	return servedWith(t, server, name, api.ServerWithRequestValueForTest(server, handler))
}

func sameAnswer(a, b *httptest.ResponseRecorder) bool {
	return a.Code == b.Code && a.Body.String() == b.Body.String() && maps.EqualFunc(a.Header(), b.Header(), slices.Equal)
}

// TestAModulesHandlerAnswersAsThisPackagesOwnDoes serves one row twice behind its whole chain, with
// a handler that the server's own functions answer for, and with a module's, which reads the request
// value. The two get one answer, one refusal and one error line, which names the call of the
// module's handler.
func TestAModulesHandlerAnswersAsThisPackagesOwnDoes(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	handler, _, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Logger: slog.New(slog.NewJSONHandler(logs, nil))})
	key := testserver.CreateTestIssue(t, handler, "TEST", "Issue")
	const row = "POST /api/v1/issues/{key}/comments"
	for _, test := range []struct {
		name   string
		own    error
		module error
		status int
		says   string
		logged bool
	}{
		{name: "an answer that names its recipients", status: http.StatusCreated, says: `"write_recipients":{`},
		{name: "a refusal by code", own: core.Errorf(apicode.CapExceededTooLarge, "too <%s>", "big"), module: core.Errorf(apicode.CapExceededTooLarge, "too <%s>", "big"),
			status: http.StatusRequestEntityTooLarge, says: `{"code":"CAP_EXCEEDED","error":"too \u003cbig\u003e"}`},
		{name: "a missing row", own: pgx.ErrNoRows, module: fmt.Errorf("read the thing: %w", pgx.ErrNoRows),
			status: http.StatusNotFound, says: `{"code":"NOT_FOUND","error":"not found"}`},
		{name: "a fault", own: errors.New("the store is gone"), module: errors.New("the store is gone"),
			status: http.StatusInternalServerError, says: `{"code":"INTERNAL","error":"internal server error"}`, logged: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			site := ""
			own := servedWith(t, server, row, func(w http.ResponseWriter, r *http.Request) {
				if test.own != nil {
					server.WriteHandlerError(w, r, test.own)
					return
				}
				routing.WriteJSON(w, http.StatusCreated, map[string]string{"id": "a & b"})
			})
			module := servedByModule(t, server, row, func(w http.ResponseWriter, r *http.Request) {
				if _, held := routing.RequestOf(r.Context()); !held {
					t.Error("the request reached the module's handler with no request value")
					return
				}
				if test.module != nil {
					pc, _, line, _ := runtime.Caller(0)
					name := runtime.FuncForPC(pc).Name()
					site = fmt.Sprintf("%s:%d", name[strings.LastIndexByte(name, '/')+1:], line+3)
					routing.WriteError(w, r, test.module)
					return
				}
				routing.WriteJSON(w, http.StatusCreated, map[string]string{"id": "a & b"})
			})
			target := "/api/v1/issues/" + key + "/comments"
			want := apitest.DispatchRequest(t, own, http.MethodPost, target, map[string]string{"body": "hello"}, "alice")
			before := logs.Len()
			got := apitest.DispatchRequest(t, module, http.MethodPost, target, map[string]string{"body": "hello"}, "alice")
			if want.Code != test.status || !strings.Contains(want.Body.String(), test.says) {
				t.Fatalf("the server's own handler answered %d %s, want %d with %s", want.Code, want.Body, test.status, test.says)
			}
			if !sameAnswer(got, want) {
				t.Errorf("the module's handler answered %d %v %q, want the server's own %d %v %q",
					got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
			}
			var sites []any
			for _, line := range logtest.JSONLines(t, logs.String()[before:]) {
				if line["msg"] == "dispatch: API handler failed" {
					sites = append(sites, line["site"])
				}
			}
			if test.logged != (len(sites) == 1) || test.logged && sites[0] != site {
				t.Errorf("the module's answer logged a fault at %v, want one only for a fault (%t), at the handler's own call %s", sites, test.logged, site)
			}
		})
	}
}

// TestAModulesHandlerReadsItsRequestAndItsCaller: a module's handler reads the request that reached
// it, and each form of the caller that the server's own handlers resolve, for a browser, a person's
// token and a token with no scope.
func TestAModulesHandlerReadsItsRequestAndItsCaller(t *testing.T) {
	t.Parallel()
	handler, database, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	key := testserver.CreateTestIssue(t, handler, "TEST", "Issue")
	const row = "GET /api/v1/issues/{key}"
	target := "/api/v1/issues/" + key + "?session=ses-1"
	scopeless, person := testserver.PersonalTokenHolding(t, database), testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	session := &model.Actor{Kind: "session", ID: "ses-2"}

	t.Run("the request", func(t *testing.T) {
		read := false
		apitest.DispatchRequest(t, servedByModule(t, server, row, func(_ http.ResponseWriter, r *http.Request) {
			request, held := routing.RequestOf(r.Context())
			if !held {
				return
			}
			read = true
			if request.PathValue("key") != key || request.Version != 1 || request.Headers.Get("X-Dispatch-User") != "alice" || request.Query != nil {
				t.Errorf("the handler read key %q, version %d, user %q and query %v, want %s, 1, alice and no decoder's read",
					request.PathValue("key"), request.Version, request.Headers.Get("X-Dispatch-User"), request.Query, key)
			}
		}), http.MethodGet, target, nil, "alice")
		if !read {
			t.Error("the request reached the module's handler with no request value")
		}
	})

	admitted := func(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
		actor, _, ok := server.AdmittedCaller(w, r)
		return actor, ok
	}
	for _, form := range []struct {
		name                       string
		own                        func(http.ResponseWriter, *http.Request) (model.Actor, bool)
		module                     func(routing.Callers) (any, error)
		browser, person, scopeless int
	}{
		{"the optional caller", admitted, func(callers routing.Callers) (any, error) {
			actor, _, err := callers.Optional()
			return actor, err
		}, http.StatusOK, http.StatusOK, http.StatusOK},
		{"the admitted caller", admitted, func(callers routing.Callers) (any, error) {
			actor, human, err := callers.Admitted()
			if caller := actor.(model.Actor); human != (caller.Kind == "user" && caller.Credential.TokenID == "") {
				t.Errorf("the admitted caller %+v is a person at a browser: %t", caller, human)
			}
			return actor, err
		}, http.StatusOK, http.StatusOK, http.StatusOK},
		{"the caller a body's session names", func(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
			return server.RequireActor(w, r, session)
		}, func(callers routing.Callers) (any, error) { return callers.From(session) },
			http.StatusOK, http.StatusOK, http.StatusOK},
		{"the caller where the body names no one", func(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
			return server.RequireActor(w, r, nil)
		}, func(callers routing.Callers) (any, error) { return callers.From(nil) },
			http.StatusOK, http.StatusBadRequest, http.StatusBadRequest},
		{"the acting person", server.ActingPerson, func(callers routing.Callers) (any, error) { return callers.Person() },
			http.StatusOK, http.StatusOK, http.StatusForbidden},
	} {
		own := servedWith(t, server, row, func(w http.ResponseWriter, r *http.Request) {
			if actor, ok := form.own(w, r); ok {
				routing.WriteJSON(w, http.StatusOK, actor)
			}
		})
		module := servedByModule(t, server, row, func(w http.ResponseWriter, r *http.Request) {
			request, held := routing.RequestOf(r.Context())
			if !held {
				return
			}
			actor, err := form.module(request.Callers)
			if err != nil {
				routing.WriteError(w, r, err)
				return
			}
			routing.WriteJSON(w, http.StatusOK, actor.(model.Actor))
		})
		for _, caller := range []struct {
			name, token string
			status      int
		}{{"a browser", "", form.browser}, {"a person's token", person, form.person}, {"a token with no scope", scopeless, form.scopeless}} {
			t.Run(form.name+" for "+caller.name, func(t *testing.T) {
				send := func(handler http.Handler) *httptest.ResponseRecorder {
					if caller.token == "" {
						return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
					}
					return apitest.TokenRequest(t, handler, http.MethodGet, target, nil, caller.token, "")
				}
				want, got := send(own), send(module)
				if want.Code != caller.status {
					t.Fatalf("the server's own handler answered %d %s, want %d", want.Code, want.Body, caller.status)
				}
				if !sameAnswer(got, want) {
					t.Errorf("the module's handler answered %d %v %q, want the server's own %d %v %q",
						got.Code, got.Header(), got.Body, want.Code, want.Header(), want.Body)
				}
			})
		}
	}
}

// TestTheRequestsViewerIsTheOneItsSightGateRead: the viewer that a module's handler asks for is the
// one that the row's sight gate read, and takes no statement of its own.
func TestTheRequestsViewerIsTheOneItsSightGateRead(t *testing.T) {
	t.Parallel()
	sent := &storetest.SentStatements{}
	handler, _, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: storetest.SentStore(t, storetest.Open(t), sent)})
	key := testserver.CreateTestIssue(t, handler, "TEST", "Issue")
	var held, afresh []storetest.SentStatement
	apitest.DispatchRequest(t, servedByModule(t, server, "GET /api/v1/issues/{key}", func(_ http.ResponseWriter, r *http.Request) {
		request, _ := routing.RequestOf(r.Context())
		before := sent.StatementCount()
		seen, err := request.Callers.Viewer(r.Context())
		if err != nil {
			t.Errorf("read the viewer: %v", err)
			return
		}
		held = sent.StatementsSince(before)
		caller, _, _ := core.AdmittedCallerOf(r)
		before = sent.StatementCount()
		want, err := server.ViewerOf(r.Context(), caller)
		if err != nil {
			t.Errorf("read the viewer afresh: %v", err)
			return
		}
		afresh = sent.StatementsSince(before)
		if got, ok := seen.(model.Viewer); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("the viewer is %+v, want the admitted caller's, %+v", seen, want)
		}
	}), http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	if len(afresh) == 0 {
		t.Fatal("a viewer read afresh sent no statement, so the count below would show nothing")
	}
	for _, statement := range held {
		if slices.ContainsFunc(afresh, func(read storetest.SentStatement) bool { return read.SQL == statement.SQL }) {
			t.Errorf("the viewer took a statement of its own behind the sight gate, which had read it: %s", statement.SQL)
		}
	}
	if blind := sent.Blind(); len(blind) > 0 {
		t.Errorf("the recorder could not read what the server sent: %v", blind)
	}
}
