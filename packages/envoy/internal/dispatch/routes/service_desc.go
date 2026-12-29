package routes

import (
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
)

func ServiceDescLink(next http.Handler) http.Handler {
	const link = "<" + api.OpenAPIV2Path + `>; rel="service-desc"`
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isReservedPath(r.URL.Path, apiV2Roots) {
			header := w.Header()
			if !slices.Contains(header.Values("Link"), link) {
				header.Add("Link", link)
			}
		}
		next.ServeHTTP(w, r)
	})
}
