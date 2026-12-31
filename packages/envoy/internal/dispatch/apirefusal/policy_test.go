package apirefusal_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

const notDeclared = "dispatch: refusal code not declared by its route"

//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestWriteChecksTheCodeAgainstItsRoutesPolicy(t *testing.T) {
	handlerCodes := apicode.NewSet(apicode.AcceptFailed, apicode.ParentCycle, apicode.InternalError)
	layerCodes := apicode.NewSet(apicode.OriginRefused, apicode.InternalError)
	for _, row := range []struct {
		kind       string
		inHandler  bool
		checkLayer bool
		code       apicode.Code
		violation  bool
	}{
		{"a handler write of a declared code", true, true, apicode.AcceptFailed, false},
		{"a handler write of a code only the layers declare", true, true, apicode.OriginRefused, true},
		{"a handler write of an undeclared code", true, true, apicode.IssueNotFound, true},
		{"a handler write of a code that shares the name of a declared one", true, true, apicode.DependencyCycle, true},
		{"a handler write of the other code of that name", true, true, apicode.ParentCycle, false},
		{"a handler write of a server code", true, true, apicode.SigninFailed, true},
		{"a layer write of a declared code", false, true, apicode.OriginRefused, false},
		{"a layer write of a code only the handler declares", false, true, apicode.AcceptFailed, true},
		{"a layer write of an undeclared code", false, true, apicode.IssueNotFound, true},
		{"a layer write on a route whose layers are not checked", false, false, apicode.IssueNotFound, false},
		{"a handler write on a route whose layers are not checked", true, false, apicode.IssueNotFound, true},
	} {
		t.Run(row.kind, func(t *testing.T) {
			records := recordLogs(t)
			var violations []apirefusal.Violation
			policy := &apirefusal.RoutePolicy{
				Route:        "GET /api/v2/scratch",
				HandlerCodes: handlerCodes,
				LayerCodes:   layerCodes,
				CheckLayer:   row.checkLayer,
				Report:       func(v apirefusal.Violation) { violations = append(violations, v) },
			}
			request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
			ctx := apirefusal.WithRoutePolicy(request.Context(), policy)
			if row.inHandler {
				ctx = apirefusal.WithHandlerScope(ctx)
			}
			got := serve(func(w http.ResponseWriter, _ *http.Request) {
				apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, row.code, "m")
			})
			name, status, _, _ := apirefusal.RenderCode(apirefusal.V2, row.code, 0)
			requireAnswer(t, got, status, plainBody(name, "m"))
			if !row.violation {
				if len(violations) != 0 {
					t.Errorf("recorded %+v, want no violation", violations)
				}
				if logged := records.Records(); len(logged) != 0 {
					t.Errorf("the writer logged %d records for a declared code", len(logged))
				}
				return
			}
			wantScope := apirefusal.ScopeLayer
			if row.inHandler {
				wantScope = apirefusal.ScopeHandler
			}
			if len(violations) != 1 || violations[0].Route != "GET /api/v2/scratch" || violations[0].Scope != wantScope || violations[0].Code != row.code {
				t.Errorf("recorded %+v, want one violation of %s by the %s", violations, row.code, wantScope)
			}
			if logged := records.Records(); len(logged) != 0 {
				t.Errorf("the writer logged %d records for a violation its policy reports", len(logged))
			}
		})
	}

	t.Run("a policy with no reporter logs the violation and answers unchanged", func(t *testing.T) {
		records := recordLogs(t)
		policy := &apirefusal.RoutePolicy{Route: "GET /api/v2/scratch", HandlerCodes: handlerCodes}
		request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
		ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
		got := serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, apicode.IssueNotFound, "m")
		})
		requireAnswer(t, got, http.StatusNotFound, plainBody(apicode.IssueNotFound.Name(), "m"))
		logged := records.Records()
		if len(logged) != 1 || logged[0].Level != slog.LevelError || logged[0].Message != notDeclared {
			t.Fatalf("the writer logged %d records, want the one ERROR %q", len(logged), notDeclared)
		}
		attrs := attrsOf(logged[0])
		if attrs["route"].String() != "GET /api/v2/scratch" || attrs["scope"].String() != "handler" || attrs["code"].String() != apicode.IssueNotFound.String() {
			t.Errorf("the line names route %q, scope %q and code %q", attrs["route"], attrs["scope"], attrs["code"])
		}
	})

	t.Run("a code the writer replaces with INTERNAL is checked as INTERNAL", func(t *testing.T) {
		recordLogs(t)
		var violations []apirefusal.Violation
		policy := &apirefusal.RoutePolicy{
			Route:        "GET /api/v2/scratch",
			HandlerCodes: apicode.NewSet(apicode.AcceptFailed),
			Report:       func(v apirefusal.Violation) { violations = append(violations, v) },
		}
		request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
		ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
		got := serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, apicode.InvalidFrame, "m")
		})
		requireAnswer(t, got, http.StatusInternalServerError, plainBody("INTERNAL", "m"))
		if len(violations) != 1 || violations[0].Code != apicode.InternalError {
			t.Errorf("recorded %+v, want the one violation of INTERNAL", violations)
		}
	})

	t.Run("each request's own receiver hears that request's violations beside the route's report", func(t *testing.T) {
		records := recordLogs(t)
		var reported []apirefusal.Violation
		policy := &apirefusal.RoutePolicy{
			Route:        "GET /api/v2/scratch",
			HandlerCodes: handlerCodes,
			Report:       func(v apirefusal.Violation) { reported = append(reported, v) },
		}
		heard := map[apicode.Code][]apirefusal.Violation{}
		for _, code := range []apicode.Code{apicode.IssueNotFound, apicode.AcceptFailed} {
			request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
			ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
			ctx = apirefusal.WithViolationReport(ctx, func(v apirefusal.Violation) { heard[code] = append(heard[code], v) })
			got := serve(func(w http.ResponseWriter, _ *http.Request) {
				apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, code, "m")
			})
			name, status, _, _ := apirefusal.RenderCode(apirefusal.V2, code, 0)
			requireAnswer(t, got, status, plainBody(name, "m"))
		}
		want := []apirefusal.Violation{{Route: "GET /api/v2/scratch", Scope: apirefusal.ScopeHandler, Code: apicode.IssueNotFound, Detail: "the code is not declared by its route"}}
		if !slices.Equal(heard[apicode.IssueNotFound], want) {
			t.Errorf("the receiver of the request that wrote %s heard %+v, want %+v", apicode.IssueNotFound, heard[apicode.IssueNotFound], want)
		}
		if got := heard[apicode.AcceptFailed]; len(got) != 0 {
			t.Errorf("the receiver of the request that wrote the declared %s heard %+v, want nothing", apicode.AcceptFailed, got)
		}
		if !slices.Equal(reported, want) {
			t.Errorf("the route's report heard %+v, want %+v", reported, want)
		}
		if logged := records.Records(); len(logged) != 0 {
			t.Errorf("the writer logged %d records for a violation its policy reports", len(logged))
		}
	})

	t.Run("a policy with no report still logs the violation its request's receiver hears", func(t *testing.T) {
		records := recordLogs(t)
		var received []apirefusal.Violation
		policy := &apirefusal.RoutePolicy{Route: "GET /api/v2/scratch", HandlerCodes: handlerCodes}
		request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
		ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
		ctx = apirefusal.WithViolationReport(ctx, func(v apirefusal.Violation) { received = append(received, v) })
		serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, apicode.IssueNotFound, "m")
		})
		if len(received) != 1 || received[0].Code != apicode.IssueNotFound || received[0].Scope != apirefusal.ScopeHandler {
			t.Errorf("the request's receiver heard %+v, want the one violation of %s by the handler", received, apicode.IssueNotFound)
		}
		if logged := records.Records(); len(logged) != 1 || logged[0].Message != notDeclared {
			t.Errorf("the writer logged %d records, want the one %q", len(logged), notDeclared)
		}
	})

	t.Run("the undeclared code of a buffered answer is reported only where its caller sends it", func(t *testing.T) {
		recordLogs(t)
		var reported []apicode.Code
		policy := &apirefusal.RoutePolicy{
			Route:        "GET /api/v2/scratch",
			HandlerCodes: handlerCodes,
			Report:       func(v apirefusal.Violation) { reported = append(reported, v.Code) },
		}
		request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
		outer, reportOuter := apirefusal.HoldViolations(apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy)))
		write := func(code apicode.Code) func() {
			ctx, report := apirefusal.HoldViolations(outer)
			apirefusal.Write(httptest.NewRecorder(), request.WithContext(ctx), apirefusal.V2, code, "m")
			return report
		}
		write(apicode.OriginRefused)
		write(apicode.IssueNotFound)()
		if len(reported) != 0 {
			t.Fatalf("reported %v while the answer was held, want nothing", reported)
		}
		reportOuter()
		if want := []apicode.Code{apicode.IssueNotFound}; !slices.Equal(reported, want) {
			t.Errorf("reported %v, want %v, the code of the answer that was sent", reported, want)
		}
	})

	t.Run("a nil policy holds a request to none", func(t *testing.T) {
		records := recordLogs(t)
		var received []apirefusal.Violation
		request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
		ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), nil))
		ctx = apirefusal.WithViolationReport(ctx, func(v apirefusal.Violation) { received = append(received, v) })
		got := serve(func(w http.ResponseWriter, _ *http.Request) {
			apirefusal.Write(w, request.WithContext(ctx), apirefusal.V2, apicode.IssueNotFound, "m")
		})
		requireAnswer(t, got, http.StatusNotFound, plainBody(apicode.IssueNotFound.Name(), "m"))
		if logged := records.Records(); len(logged) != 0 {
			t.Errorf("the writer logged %d records for a request with no policy", len(logged))
		}
		if len(received) != 0 {
			t.Errorf("the request's receiver heard %+v for a request with no policy", received)
		}
	})
}

func TestTheRouteContextHelpers(t *testing.T) {
	t.Parallel()
	t.Run("the handler scope is the context's own", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		if apirefusal.InHandlerScope(ctx) {
			t.Error("a bare context is in the handler's scope")
		}
		inHandler := apirefusal.WithHandlerScope(ctx)
		if !apirefusal.InHandlerScope(inHandler) {
			t.Error("the context WithHandlerScope made is not in the handler's scope")
		}
		if apirefusal.InHandlerScope(ctx) {
			t.Error("WithHandlerScope marked the context it was given")
		}
		type key struct{}
		if !apirefusal.InHandlerScope(context.WithValue(inHandler, key{}, 1)) {
			t.Error("a context derived from the handler's is not in its scope")
		}
	})
	t.Run("a scope prints as its name", func(t *testing.T) {
		t.Parallel()
		if got := fmt.Sprint(apirefusal.ScopeHandler, apirefusal.ScopeLayer); got != "handler layer" {
			t.Errorf("the scopes print as %q, want %q", got, "handler layer")
		}
	})
}
