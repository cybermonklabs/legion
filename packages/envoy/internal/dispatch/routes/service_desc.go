package routes

import (
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func ServiceDescLink(next http.Handler) http.Handler {
	const link = "<" + requestkit.OpenAPIV2Path + `>; rel="service-desc"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if namesRoot(r.URL.EscapedPath(), apiV2Roots) {
			header := w.Header()
			if !slices.Contains(header.Values("Link"), link) {
				header.Add("Link", link)
			}
		}
		next.ServeHTTP(w, r)
	})
}
