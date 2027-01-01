package routes

import (
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func ServiceDescLink(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path := r.URL.EscapedPath(); namesRoot(path, apiV2Roots) {
			document := requestkit.OpenAPIV2Path
			if namesRoot(path, internalRoots) {
				document = api.OpenAPIInternalPath
			}
			header, link := w.Header(), "<"+document+">"+core.ServiceDescRel
			if !slices.Contains(header.Values("Link"), link) {
				header.Add("Link", link)
			}
		}
		next.ServeHTTP(w, r)
	})
}
