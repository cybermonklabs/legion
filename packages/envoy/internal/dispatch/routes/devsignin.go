package routes

import (
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/refusalform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

func DevSignInOrigin(serverURL string) (string, error) {
	parsed, ok := parseLoopbackURL(serverURL)
	if !ok {
		return "", fmt.Errorf("DISPATCH_DEV_SIGNIN=1 is for a loopback origin only: the dashboard origin %q (DISPATCH_SERVER_URL, or dispatch.serverUrl in envoy.json) must name 127.0.0.1, [::1] or localhost", serverURL)
	}
	return parsed.Host, nil
}

// LoopbackURL reports whether net/http sends a request for raw to this machine itself, which holds a credential here.
// Unlike LoopbackName it refuses a localhost not in lower case, since net/http sends that one to HTTP_PROXY.
func LoopbackURL(raw string) bool {
	parsed, ok := parseLoopbackURL(raw)
	return ok && (parsed.Hostname() == "localhost" || LoopbackIP(parsed.Hostname()))
}

func parseLoopbackURL(raw string) (*url.URL, bool) {
	parsed, err := url.Parse(raw)
	if err != nil || !LoopbackName(parsed.Hostname()) {
		return nil, false
	}
	return parsed, true
}

func LoopbackName(host string) bool {
	return strings.EqualFold(host, "localhost") || LoopbackIP(host)
}

func LoopbackIP(host string) bool {
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Zone() == "" && !addr.Is4In6() && addr.IsLoopback()
}

func LoopbackHostPort(address string) bool {
	host, _, err := net.SplitHostPort(address)
	return err == nil && LoopbackIP(host)
}

var forwardingHeaders = []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-IP", "Via"}

func (r *router) authDevSignIn(w http.ResponseWriter, req *http.Request) {
	if !LoopbackHostPort(req.RemoteAddr) {
		apirefusal.Write(w, req, refusalform.V1, apicode.DevSigninForbidden, fmt.Sprintf("dev sign-in serves loopback peers only, not %s", req.RemoteAddr))
		return
	}
	for _, name := range forwardingHeaders {
		if _, present := req.Header[http.CanonicalHeaderKey(name)]; present {
			apirefusal.Write(w, req, refusalform.V1, apicode.DevSigninForbidden, "dev sign-in refuses a forwarded request: "+name+" is set")
			return
		}
	}
	email := strings.ToLower(strings.TrimSpace(req.URL.Query().Get("login")))
	if email == "" {
		apirefusal.Write(w, req, refusalform.V1, apicode.DevSigninInput, "login query parameter required")
		return
	}
	page, ok := devSignInReturn(req.URL.Query().Get("next"), r.ctx.devSignInOrigin)
	if !ok {
		apirefusal.Write(w, req, refusalform.V1, apicode.DevSigninInput, "next must name a page of the dashboard origin "+r.ctx.devSignInOrigin)
		return
	}
	if err := r.ctx.People.Record(req.Context(), email); err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: dev sign-in could not record the person", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
		}
		apirefusal.Write(w, req, refusalform.V1, apicode.SigninRecordFailed, "record person")
		return
	}
	if !r.issueSession(w, req, email, "", "") {
		return
	}
	slog.Warn("dispatch: dev sign-in minted a session cookie", "email", email, "remote_addr", req.RemoteAddr)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, req, r.ctx.devSignInOrigin+"/"+strings.TrimPrefix(page, "/"), http.StatusFound)
}

func devSignInReturn(next, origin string) (string, bool) {
	if next == "" {
		return "/", true
	}
	if strings.HasPrefix(next, "//") || strings.Contains(next, `\`) || strings.IndexFunc(next, unicode.IsControl) >= 0 {
		return "", false
	}
	parsed, err := url.Parse(next)
	if err != nil || parsed.Opaque != "" || parsed.User != nil {
		return "", false
	}
	page := parsed.EscapedPath()
	if parsed.Scheme != "" || parsed.Host != "" {
		if parsed.Scheme == "" || !strings.EqualFold(parsed.Scheme+"://"+parsed.Host, origin) {
			return "", false
		}
		if page == "" {
			page = "/"
		}
	}
	if !strings.HasPrefix(page, "/") || strings.HasPrefix(parsed.Path, "//") ||
		strings.Contains(parsed.Path, `\`) || strings.IndexFunc(parsed.Path, unicode.IsControl) >= 0 {
		return "", false
	}
	if parsed.RawQuery != "" {
		page += "?" + parsed.RawQuery
	}
	if parsed.Fragment != "" {
		page += "#" + parsed.EscapedFragment()
	}
	return page, true
}

func requireHost(host string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.EqualFold(req.Host, host) {
			apirefusal.Write(w, req, routing.FormOfPath(req), apicode.HostMismatch, fmt.Sprintf("request Host %q is not the dashboard origin %q", req.Host, host))
			return
		}
		next.ServeHTTP(w, req)
	})
}
