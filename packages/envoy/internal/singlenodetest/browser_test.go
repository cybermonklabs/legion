//go:build onemachine

package singlenodetest

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func (s *scenario) browserIssuer(t *testing.T) string {
	t.Helper()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "browser-signin")
	issuer.EnableCodeFlow(key, "setup-browser", "setup-browser-secret", s.dispatchURL+"/auth/callback")
	issuer.SignInByDefault(map[string]any{"sub": "setup-owner", "email": "setup-owner@example.com", "email_verified": true})
	listen, err := net.Listen("tcp", "0.0.0.0:0")
	require.NoError(t, err)
	port := listen.Addr().(*net.TCPAddr).Port
	gateway := strings.TrimSpace(mustDocker(t, "network", "inspect", "-f", "{{(index .IPAM.Config 0).Gateway}}", s.fixtureNetwork))
	require.NotEmpty(t, gateway)
	publicURL := (&url.URL{Scheme: "http", Host: net.JoinHostPort(gateway, strconvPort(port))}).String()
	issuer.AdvertiseIssuer(publicURL)
	issuer.SpoilIDTokens(func(claims map[string]any) { claims["iss"] = publicURL })
	backend, err := url.Parse(issuer.URL())
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(backend)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/.well-known/openid-configuration" {
			response, err := http.Get(issuer.URL() + r.URL.RequestURI())
			if err != nil {
				http.Error(w, "sign-in fixture unavailable", http.StatusBadGateway)
				return
			}
			defer response.Body.Close()
			raw, err := io.ReadAll(response.Body)
			if err != nil {
				http.Error(w, "sign-in fixture read failed", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, strings.ReplaceAll(string(raw), issuer.URL(), publicURL))
			return
		}
		proxy.ServeHTTP(w, r)
	})
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listen) }()
	t.Cleanup(func() { _ = server.Close() })
	s.writeEnvironment(t, s.envFile, map[string]string{
		"DISPATCH_SIGNIN_ISSUER":        publicURL,
		"DISPATCH_SIGNIN_CLIENT_ID":     "setup-browser",
		"DISPATCH_SIGNIN_CLIENT_SECRET": "setup-browser-secret",
		"DISPATCH_SIGNIN_DOMAIN":        "example.com",
	})
	return publicURL
}

func strconvPort(port int) string {
	raw, _ := json.Marshal(port)
	return string(raw)
}

func (s *scenario) browserSignIn(t *testing.T) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := &http.Client{Jar: jar, Timeout: time.Minute}
	response, err := client.Get(s.dispatchURL + "/auth/start")
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	require.Equal(t, http.StatusOK, response.StatusCode)
	browser, err := url.Parse(s.dispatchURL)
	require.NoError(t, err)
	found := false
	for _, cookie := range jar.Cookies(browser) {
		found = found || cookie.Name == "dsession"
	}
	require.True(t, found, "real sign-in callback issued no browser session cookie")
	response, err = client.Get(s.dispatchURL + "/api/v2/me")
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode)
	var caller map[string]any
	require.NoError(t, json.NewDecoder(response.Body).Decode(&caller))
	require.Equal(t, "user", caller["kind"])
	require.Equal(t, "setup-owner@example.com", caller["person"])
	s.evidence(t, "browser-signin.json", map[string]any{"origin": s.dispatchURL, "caller": caller})
}
