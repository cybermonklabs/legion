package routes

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func ServiceDescLink(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path := r.URL.EscapedPath(); namesRoot(path, apiV2Roots) {
			document := api.OpenAPIV2Path
			if namesRoot(path, internalRoots) {
				document = api.OpenAPIInternalPath
			}
			header, link := w.Header(), "<"+document+`>; rel="service-desc"`
			if !slices.Contains(header.Values("Link"), link) {
				header.Add("Link", link)
			}
		}
		next.ServeHTTP(w, r)
	})
}
