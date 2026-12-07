package routes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var authStartPath = routing.Mount(routing.RouterMux, http.MethodGet, "/auth/start", "Starts browser sign-in with the configured issuer.")
var authCallbackPath = routing.Mount(routing.RouterMux, http.MethodGet, "/auth/callback", "Completes issuer sign-in and sets the session cookie.")
var authLogoutPath = routing.Mount(routing.RouterMux, http.MethodPost, "/auth/logout", "Revokes the browser session and clears its cookie.")
var authWhoamiPath = routing.Mount(routing.RouterMux, http.MethodGet, "/auth/whoami", "Returns the browser's sign-in status and identity.")
var githubRESTPath = routing.Mount(routing.RouterMux, "", githubapi.Prefix, "Proxies GitHub REST reads.")
var dashboardPath = routing.Mount(routing.RouterMux, "", "/", "Serves the dashboard shell and its assets.")
var devSignInPath = routing.Mount(routing.RouterMux, http.MethodGet, "/auth/_dev/signin", "Sets a session cookie without an issuer when local dev sign-in is enabled.")
var rumForwardMount = routing.Mount(routing.RouterMux, http.MethodPost, rumForwardPath, "Forwards authenticated browser RUM batches without disclosing the intake origin.")
