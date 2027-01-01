package routes

import (
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func ServiceDescLink(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if path := r.URL.EscapedPath(); routing.UnderV2(path) {
			document := requestkit.OpenAPIV2Path
			if routing.UnderRoot(path, core.InternalPrefix) {
				document = requestkit.OpenAPIInternalPath
			}
			header, link := w.Header(), "<"+document+">"+core.ServiceDescRel
			if !slices.Contains(header.Values("Link"), link) {
				header.Add("Link", link)
			}
		}
		next.ServeHTTP(w, r)
	})
}
