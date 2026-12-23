package routes

import (
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// writeSignInRefusal answers a request whose caller lookup failed with err, as identity.WriteError
// answers it, and says why in the log. A request its own client closed reads 499 with
// accesslog.ClosedByClient's one debug line. Any other failure answered with a 5xx writes one WARN
// line naming the route, the code and the cause as docs.LoggedFault names it: never err or its
// text, whose chain can carry the caller's identity (CodeQL go/clear-text-logging). A 401 writes
// no line, since a missing sign-in is no fault of the server's.
func writeSignInRefusal(w http.ResponseWriter, req *http.Request, err error) {
	if !accesslog.ClosedByClient(w, err) {
		if code, _ := identity.Refusal(err); code.V1Status() >= http.StatusInternalServerError {
			slog.Warn("dispatch: caller lookup failed", "route", accesslog.RouteOf(req.Context()), "code", code.V1Name(), "error", docs.LoggedFault(err))
		}
	}
	identity.WriteError(w, err)
}
