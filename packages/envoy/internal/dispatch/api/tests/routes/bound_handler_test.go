//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func sameAnswer(a, b *httptest.ResponseRecorder) bool {
	return a.Code == b.Code && a.Body.String() == b.Body.String() && maps.EqualFunc(a.Header(), b.Header(), slices.Equal)
}

// TestAModulesHandlerReadsItsRequestAndItsCaller: the request value that the server gives a module's
// handler holds the request that reached it, and each form of the caller that the server's own handlers
// resolve, for a browser, a person's token and a token with no scope.
func TestAModulesHandlerReadsItsRequestAndItsCaller(t *testing.T) {
	t.Parallel()
	handler, database, _, server := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	key := testserver.CreateTestIssue(t, handler, "TEST", "Issue")
	const row = "GET /api/v1/issues/{key}"
	target := "/api/v1/issues/" + key + "?session=ses-1"
	scopeless, person := testserver.PersonalTokenHolding(t, database), testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	session := &model.Actor{Kind: "session", ID: "ses-2"}
	requestValue := api.ServerBackgroundForTest(server).Request

	t.Run("the request", func(t *testing.T) {
		read := false
		apitest.DispatchRequest(t, servedWith(t, server, row, func(_ http.ResponseWriter, r *http.Request) {
			request := requestValue(r)
			read = true
			if request.PathValue("key") != key || request.Version != 1 || request.Headers.Get("X-Dispatch-User") != "alice" || request.Query != nil {
				t.Errorf("the handler read key %q, version %d, user %q and query %v, want %s, 1, alice and no decoder's read",
					request.PathValue("key"), request.Version, request.Headers.Get("X-Dispatch-User"), request.Query, key)
			}
		}), http.MethodGet, target, nil, "alice")
		if !read {
			t.Error("the request did not reach the row's handler")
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
		module := servedWith(t, server, row, func(w http.ResponseWriter, r *http.Request) {
			actor, err := form.module(requestValue(r).Callers)
			if err != nil {
				server.WriteHandlerError(w, r, err)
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
	requestValue := api.ServerBackgroundForTest(server).Request
	var held, afresh []storetest.SentStatement
	apitest.DispatchRequest(t, servedWith(t, server, "GET /api/v1/issues/{key}", func(_ http.ResponseWriter, r *http.Request) {
		request := requestValue(r)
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
