package cijobs

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTheHTTPRouteKeepsAProxyConnectGrantEndAsAnAnswer(t *testing.T) {
	t.Parallel()
	proxy := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			githubtest.Unexpected(t, w, r)
			return
		}
		w.Header().Set("X-Grant-State", "ended")
		w.WriteHeader(http.StatusProxyAuthRequired)
	}})
	tr, err := newHTTPTransport(func(string) string { return "placeholder-never-printed" }, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	transport := tr.Client.Transport.(*http.Transport)
	u, _ := url.Parse(proxy.URL)
	transport.Proxy = http.ProxyURL(u)
	defer transport.CloseIdleConnections()
	a, err := tr.Get(t.Context(), "rate_limit")
	if err != nil || a.Status != 407 || a.Header.Get("X-Grant-State") != "ended" {
		t.Fatalf("CONNECT refusal %+v %v", a, err)
	}
}
