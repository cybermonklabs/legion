package routes

import (
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

// ServiceDescLink sets `Link: </api/v2/openapi>; rel="service-desc"` (RFC 8631) on every answer to
// a request whose path, as the client sent it and before any cleaning, is /api/v2 or under it, so
// a client finds the server's own OpenAPI document from any /api/v2 answer. It sets the header
// before next runs and adds to it, so every later writer keeps it, a handler's own Link beside it.
// dispatchHandler mounts it outside its own mux, whose redirect of a path that is not clean
// (/api/v2//issues) answers before New's handler sees the request, and so outside every guard New
// wraps its mux in (requireHost, resolveClientAddress), whose refusals then carry the link too.
func ServiceDescLink(next http.Handler) http.Handler {
	const link = "<" + api.OpenAPIV2Path + `>; rel="service-desc"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path := r.URL.Path; path == "/api/v2" || strings.HasPrefix(path, "/api/v2/") {
			header := w.Header()
			if !slices.Contains(header.Values("Link"), link) {
				header.Add("Link", link)
			}
		}
		next.ServeHTTP(w, r)
	})
}
