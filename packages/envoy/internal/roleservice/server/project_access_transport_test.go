package server

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testtmp"
)

const (
	visibilityAccount = "visibility-test-account"
	visibilityRoute   = "/api/v2/projects/PUBLIC/public-visibility"
)

func projectAccessValues(t *testing.T, base string, extra ...string) Values {
	t.Helper()
	path := filepath.Join(t.TempDir(), "access-token")
	if err := os.WriteFile(path, []byte(visibilityAccount+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	values, err := ReadSettings(settingsEnvironment(append([]string{
		"ENVOY_ROLE_PROJECT_ACCESS_URL=" + base,
		"ENVOY_ROLE_PROJECT_ACCESS_TOKEN_FILE=" + path,
	}, extra...)...))
	if err != nil {
		t.Fatal(err)
	}
	return values
}

type publicAuthority struct{ calls atomic.Int64 }

func (a *publicAuthority) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.calls.Add(1)
	if r.Method != http.MethodGet || r.RequestURI != visibilityRoute || r.Header.Get("Authorization") != "Bearer "+visibilityAccount {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	_, _ = w.Write([]byte(`{"project":"PUBLIC","visibility":"public"}`))
}

func serveUnix(t *testing.T, socket string, handler http.Handler) *httptest.Server {
	t.Helper()
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server
}

func TestProjectVisibilitySocketHasNoOtherRoute(t *testing.T) {
	var overTCP, overProxy publicAuthority
	direct := httptest.NewServer(&overTCP)
	t.Cleanup(direct.Close)
	proxy := httptest.NewServer(&overProxy)
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	inherited := http.DefaultTransport.(*http.Transport)
	previous := inherited.Proxy
	inherited.Proxy = http.ProxyURL(proxyURL)
	t.Cleanup(func() { inherited.Proxy = previous })

	origin := strings.TrimPrefix(direct.URL, "http://")
	overSocket := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != origin {
			w.WriteHeader(http.StatusMisdirectedRequest)
			return
		}
		new(publicAuthority).ServeHTTP(w, r)
	})
	socket := testtmp.Socket(t, "public.sock")
	first := serveUnix(t, socket, overSocket)
	public := publicProjectsOn(t.Context(), projectAccessValues(t, direct.URL, "ENVOY_ROLE_PROJECT_ACCESS_SOCKET="+socket), clock.Real())
	if allowed, err := public(t.Context(), "PUBLIC"); err != nil || !allowed {
		t.Fatalf("public over the socket = %t, %v", allowed, err)
	}
	first.Close()
	if allowed, err := public(t.Context(), "PUBLIC"); err == nil || allowed {
		t.Fatalf("public with the socket's server stopped = %t, %v; want an error", allowed, err)
	}
	serveUnix(t, socket, overSocket)
	if allowed, err := public(t.Context(), "PUBLIC"); err != nil || !allowed {
		t.Fatalf("public over the replaced socket = %t, %v", allowed, err)
	}
	if tcp, proxied := overTCP.calls.Load(), overProxy.calls.Load(); tcp != 0 || proxied != 0 {
		t.Fatalf("the socket's client reached the TCP origin %d times and the inherited proxy %d times; want neither", tcp, proxied)
	}
}

func TestProjectVisibilityFollowsNoRedirect(t *testing.T) {
	socket := testtmp.Socket(t, "public.sock")
	for name, extra := range map[string][]string{"direct": nil, "socket": {"ENVOY_ROLE_PROJECT_ACCESS_SOCKET=" + socket}} {
		t.Run(name, func(t *testing.T) {
			var target publicAuthority
			mux := http.NewServeMux()
			mux.Handle("GET /moved/", http.RedirectHandler(visibilityRoute, http.StatusFound))
			mux.Handle("/api/", &target)
			server := httptest.NewServer(mux)
			t.Cleanup(server.Close)
			if extra != nil {
				serveUnix(t, socket, mux)
			}
			public := publicProjectsOn(t.Context(), projectAccessValues(t, server.URL+"/moved", extra...), clock.Real())
			if allowed, err := public(t.Context(), "PUBLIC"); err == nil || allowed {
				t.Fatalf("public after a redirect = %t, %v; want an error", allowed, err)
			}
			if calls := target.calls.Load(); calls != 0 {
				t.Fatalf("the client followed the redirect %d times", calls)
			}
		})
	}
}

func TestProjectVisibilityStoppedProxyHasNoDirectRoute(t *testing.T) {
	server := httptest.NewTLSServer(new(publicAuthority))
	t.Cleanup(server.Close)
	proxy := testsocks5.Start(t, server.Listener.Addr().String())
	client := projectAccessHTTPClient(projectAccessValues(t, server.URL, "ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL=socks5h://"+proxy.Addr))
	t.Cleanup(client.CloseIdleConnections)
	client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}
	access := projectaccess.NewOn(clock.Real(), server.URL, projectaccesstest.StaticAccount(visibilityAccount), client)
	if allowed, err := access.Public(t.Context(), "PUBLIC"); err != nil || !allowed || len(proxy.Requests()) != 1 {
		t.Fatalf("public through the proxy = %t, %v after %+v", allowed, err, proxy.Requests())
	}
	proxy.Close()
	if allowed, err := access.Public(t.Context(), "PUBLIC"); err == nil || allowed {
		t.Fatalf("public with the proxy stopped = %t, %v; want an error", allowed, err)
	}
	direct := projectaccess.NewOn(clock.Real(), server.URL, projectaccesstest.StaticAccount(visibilityAccount), server.Client())
	if allowed, err := direct.Public(t.Context(), "PUBLIC"); err != nil || !allowed {
		t.Fatalf("public over the direct TLS route that stayed up = %t, %v", allowed, err)
	}
}

func TestProjectVisibilityProxyResolvesTheHostAndTLSNamesIt(t *testing.T) {
	server := httptest.NewTLSServer(new(publicAuthority))
	t.Cleanup(server.Close)
	proxy := testsocks5.Start(t, server.Listener.Addr().String())
	values := projectAccessValues(t, "https://example.com", "ENVOY_ROLE_PROJECT_ACCESS_PROXY_URL=socks5h://"+proxy.Addr)
	client := projectAccessHTTPClient(values)
	t.Cleanup(client.CloseIdleConnections)
	client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}
	ask := func(base string) (bool, error) {
		return projectaccess.NewOn(clock.Real(), base, projectaccesstest.StaticAccount(visibilityAccount), client).Public(t.Context(), "PUBLIC")
	}
	if allowed, err := ask(values.ProjectAccessURL); err != nil || !allowed {
		t.Fatalf("public at a host only the proxy reaches = %t, %v", allowed, err)
	}
	var refused x509.HostnameError
	if allowed, err := ask("https://wrong-host.invalid"); !errors.As(err, &refused) || allowed {
		t.Fatalf("public at a host the certificate does not name = %t, %v; want the hostname refused", allowed, err)
	}
	want := []testsocks5.Request{{AddressType: 0x03, Address: "example.com:443"}, {AddressType: 0x03, Address: "wrong-host.invalid:443"}}
	if got := proxy.Requests(); !slices.Equal(got, want) {
		t.Fatalf("the proxy received %+v, want each host unresolved: %+v", got, want)
	}
}

func TestProjectVisibilityIgnoresInheritedProxy(t *testing.T) {
	var overProxy publicAuthority
	proxy := httptest.NewServer(&overProxy)
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	inherited := http.DefaultTransport.(*http.Transport)
	previous := inherited.Proxy
	inherited.Proxy = http.ProxyURL(proxyURL)
	t.Cleanup(func() { inherited.Proxy = previous })
	server := httptest.NewServer(new(publicAuthority))
	t.Cleanup(server.Close)
	public := publicProjectsOn(t.Context(), projectAccessValues(t, server.URL), clock.Real())
	if allowed, err := public(t.Context(), "PUBLIC"); err != nil || !allowed {
		t.Fatalf("public through a dedicated direct client = %t, %v", allowed, err)
	}
	if calls := overProxy.calls.Load(); calls != 0 {
		t.Fatalf("the inherited proxy received %d authority calls", calls)
	}
}
