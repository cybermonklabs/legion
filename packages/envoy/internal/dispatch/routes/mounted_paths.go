package routes

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	githubModule   = "github"
	platformModule = "platform"
)

var authStartPath = routing.Mount(platformModule, routing.RouterMux, http.MethodGet, "/auth/start", "Starts browser sign-in with the configured issuer.")
var authCallbackPath = routing.Mount(platformModule, routing.RouterMux, http.MethodGet, "/auth/callback", "Completes issuer sign-in and sets the session cookie.")
var authLogoutPath = routing.Mount(platformModule, routing.RouterMux, http.MethodPost, "/auth/logout", "Revokes the browser session and clears its cookie.")
var authWhoamiPath = routing.Mount(platformModule, routing.RouterMux, http.MethodGet, "/auth/whoami", "Returns the browser's sign-in status and identity.")
var passkeyRegisterBeginPath = routing.Mount(platformModule, routing.RouterMux, http.MethodPost, "/auth/passkey/register/begin", "Reads an enrollment link and starts a WebAuthn enrollment.")
var passkeyRegisterFinishPath = routing.Mount(platformModule, routing.RouterMux, http.MethodPost, "/auth/passkey/register/finish", "Finishes enrollment, spends the link and starts a browser session.")
var passkeyLoginBeginPath = routing.Mount(platformModule, routing.RouterMux, http.MethodPost, "/auth/passkey/login/begin", "Starts a discoverable passkey sign-in without naming a person.")
var passkeyLoginFinishPath = routing.Mount(platformModule, routing.RouterMux, http.MethodPost, "/auth/passkey/login/finish", "Verifies a passkey for a listed person and starts a browser session.")
var githubLinkStartRoute = routing.Mount(githubModule, routing.RouterMux, http.MethodPost, "/auth/github/start",
	"Starts linking the signed-in person's GitHub account through GitHub's OAuth web flow, apart from Dispatch sign-in.")
var githubLinkCallbackRoute = routing.Mount(githubModule, routing.RouterMux, http.MethodGet, "/auth/github/callback",
	"Takes GitHub's OAuth callback at the canonical origin and relays the code to the origin the link started at, exchanging nothing.")
var githubLinkRelayRoute = routing.Mount(githubModule, routing.RouterMux, http.MethodGet, "/auth/github/complete",
	"Serves the relay document that hands GitHub's code from the address's fragment to the link's completion.")
var githubLinkCompleteRoute = routing.Mount(githubModule, routing.RouterMux, http.MethodPost, "/auth/github/complete",
	"Completes a GitHub account link for the person who started it, storing the sealed tokens of the verified GitHub account.")
var cspReportsPath = routing.Mount(platformModule, routing.RouterMux, http.MethodPost, "/api/csp-reports",
	fmt.Sprintf("Takes browser CSP reports without reading a credential or writing as anyone. "+
		"The cookie-origin guard permits any cookie, Origin or Sec-Fetch-Site. "+
		"Accepts application/csp-report and application/json as one {\"csp-report\": {...}} object, "+
		"or application/reports+json as a list; only entries of type csp-violation count. "+
		"A csp-report body's directive is effective-directive, else the first word of violated-directive. "+
		"An application/reports+json entry's directive is effectiveDirective, and the reader skips an entry without it. "+
		"Each report logs one INFO line, dispatch: CSP report, and increments envoy_dispatch_csp_reports_total{directive, format}. "+
		"blocked_origin is an http, https, ws or wss origin, a blocked keyword such as inline, eval, data or blob, "+
		"another URL's scheme without a colon, none for an empty value, or other. "+
		"page is the page URL's path, at most %d bytes; disposition is report, enforce or other. "+
		"No line includes a whole URL, query, fragment, userinfo, sample, source file or policy, which can hold a reader's data. "+
		"The process admits at most %g reports a second from all callers, with a burst of %d. "+
		"After reading a body it takes all its reports together or none. "+
		"Answers 204 without a body; 415 CSP_REPORT_TYPE_UNSUPPORTED for any other or missing Content-Type; "+
		"413 CSP_REPORT_TOO_LARGE above %d KiB or %d reports; 400 CSP_REPORT_INVALID for the wrong shape or no report; "+
		"429 CSP_REPORTS_RATE_LIMITED with Retry-After in whole seconds, at least 1, when no room remains. "+
		"A refusal logs and counts no report and increments envoy_dispatch_csp_reports_refused_total{reason} once. "+
		"A flood therefore writes one access-log line per request "+
		"and no report lines, and the refused count shows whether the report count is complete. "+
		"Other methods receive the unknown /api path's JSON 404.",
		maxCSPReportPageBytes, float64(cspReportsPerSecond), cspReportBurst, maxCSPReportBytes>>10, cspReportBurst))
var rumForwardRoute = routing.Mount(platformModule, routing.RouterMux, http.MethodPost, rumForwardPath, api.RUMForward.Description)
var internalRUMForwardRoute = routing.Mount(platformModule, routing.RouterMux, api.RUMForward.Method, api.RUMForward.Pattern, api.RUMForward.Description)
var githubRESTPath = routing.Mount(githubModule, routing.RouterMux, "", "/api/github/rest/", "Proxies GitHub REST reads.")
var dashboardPath = routing.Mount(platformModule, routing.RouterMux, "", "/", "Serves the dashboard shell and its assets.")
var devSignInPath = routing.Mount(platformModule, routing.RouterMux, http.MethodGet, "/auth/_dev/signin", "Sets a session cookie without an issuer when local dev sign-in is enabled.")

// TimedRoutes is every route that a request line can name, for the observer that times the requests
// (accesslog.Observer): the declared routes, the names their dry runs are observed under, and the
// router's names for what no mount serves, which are an unmatched address, a refused request, a file
// of another build and a script's source map. It leaves out the mounts that write no request line,
// the process mux's and the dashboard's, because a count of 0 there would say that none of their
// answers failed, and nothing counts them.
func TimedRoutes() []accesslog.TimedRoute {
	sourceMap := platform.SourceMapRoute(&core.Server{})
	timed := []accesslog.TimedRoute{
		{Pattern: unmatchedRoute},
		{Pattern: accesslog.RefusedRoute},
		{Pattern: retainedAssetRoute},
		{Method: sourceMap.Method, Pattern: sourceMap.Pattern},
	}
	untimed := map[string]bool{dashboardPath.Pattern(): true}
	for _, row := range routing.All() {
		if row.Mux == routing.ProcessMux {
			untimed[row.Pattern] = true
		}
	}
	for _, route := range api.DeclaredRoutes() {
		if !untimed[route.Pattern] {
			timed = append(timed, accesslog.TimedRoute(route))
		}
	}
	for _, route := range api.DryRunRoutes() {
		timed = append(timed, accesslog.TimedRoute{Method: route.Method, Pattern: route.Pattern + accesslog.DryRunSuffix})
	}
	return timed
}
