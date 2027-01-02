package routes

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// personPosts are the posts that read only a person's sign-in, so a bearer token beside the cookie does
// not excuse them from the origin rule.
var personPosts = []string{rumForwardPath, api.RUMForward.Pattern, githubLinkStartPath, githubLinkCompletePath}

func (r *router) enforceCookieOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if isPasskeyCeremony(req) {
			next.ServeHTTP(w, req)
			return
		}
		docSocket := opensDocumentSocket(req)
		if docSocket && r.noRooms {
			next.ServeHTTP(w, req)
			return
		}
		personRoute := docSocket || (req.Method == http.MethodPost && slices.Contains(personPosts, req.URL.Path))
		if (!personRoute && (!unsafeMethod(req.Method) || strings.TrimSpace(req.Header.Get("Authorization")) != "" || takesCSPReport(req))) ||
			(!auth.HasSessionCookie(req) && !identity.HasIAPAssertion(req)) {
			next.ServeHTTP(w, req)
			return
		}
		if r.ctx.hosts.atFormer(req) {
			apirefusal.Write(w, req, routing.FormOfPath(req), apicode.OriginRefused, "invalid request origin")
			return
		}
		if docSocket {
			next.ServeHTTP(w, req)
			return
		}
		if !r.sameBrowserOrigin(req) {
			apirefusal.Write(w, req, routing.FormOfPath(req), apicode.OriginRefused, "invalid request origin")
			return
		}
		next.ServeHTTP(w, req)
	})
}

func (r *router) sameBrowserOrigin(req *http.Request) bool {
	if origin := req.Header.Get("Origin"); origin != "" {
		return origin == r.ctx.hosts.publicOrigin(req)
	}
	return req.Header.Get("Sec-Fetch-Site") == "same-origin"
}

func takesCSPReport(req *http.Request) bool {
	return req.Method == http.MethodPost && req.URL.Path == cspReportsRoute
}

func unsafeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

func opensDocumentSocket(req *http.Request) bool {
	return req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/ws/doc/")
}
