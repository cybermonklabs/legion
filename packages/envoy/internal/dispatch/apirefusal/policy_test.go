package apirefusal_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/refusalform"
)

const notDeclared = "dispatch: refusal code not declared by its route"

//nolint:paralleltest // it swaps the default logger (recordLogs, logtest.SetDefault).
func TestAnUndeclaredCodeIsLoggedAndAnsweredUnchanged(t *testing.T) {
	records := recordLogs(t)
	policy := &apirefusal.RoutePolicy{Route: "GET /api/v2/scratch", HandlerCodes: apicode.NewSet(apicode.AcceptFailed, apicode.ParentCycle, apicode.InternalError)}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/scratch", nil)
	ctx := apirefusal.WithHandlerScope(apirefusal.WithRoutePolicy(request.Context(), policy))
	got := serve(func(w http.ResponseWriter, _ *http.Request) {
		apirefusal.Write(w, request.WithContext(ctx), refusalform.V2, apicode.IssueNotFound, "m")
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
