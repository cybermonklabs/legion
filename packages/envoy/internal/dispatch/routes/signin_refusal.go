package routes

import (
	"log/slog"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
)

func writeSignInRefusal(w http.ResponseWriter, req *http.Request, err error) {
	if !accesslog.ClosedByClient(w, err) {
		if code, _ := identity.Refusal(err); code.V1Status() >= http.StatusInternalServerError {
			slog.Warn("dispatch: caller lookup failed", append([]any{"route", accesslog.RouteOf(req.Context()), "code", code.V1Name()}, apirefusal.LogFields(err)...)...)
		}
	}
	identity.WriteError(w, req, routeRefusalForm(req), err)
}
