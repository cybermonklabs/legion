package routes

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

const forwardedForRefusal = "Dispatch reads the address of a caller behind a trusted proxy from the second-to-last entry of one X-Forwarded-For line, " +
	"the entry the proxy appends, and this request carries no such line"

const appendedForRefusal = "Dispatch reads the address of a caller behind this trusted proxy from the last entry of one X-Forwarded-For line, " +
	"the entry the proxy appends, and this request carries no such line"

func (r *router) resolveClientAddress(next http.Handler) http.Handler {
	resolve, refusal := auth.ResolveForwardedAddress, forwardedForRefusal
	if r.ctx.appendProxyClientIP {
		resolve, refusal = auth.ResolveAppendedForwardedAddress, appendedForRefusal
	}
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		address, err := resolve(req, r.ctx.trustedProxies)
		if err != nil {
			accesslog.Refused(w, req, func(w http.ResponseWriter, req *http.Request) {
				apirefusal.Write(w, req, routeRefusalForm(req), apicode.ForwardedForInvalid, refusal)
			}, r.ctx.apiDeps.Shares)
			return
		}
		next.ServeHTTP(w, req.WithContext(auth.WithForwardedAddress(req.Context(), address)))
	})
}
