//go:build e2e

package main

// TestTheCopysPeopleSignInThroughTheServersOwnCodeAtTheStandIn is the live proof of the copy's
// sign-in: it starts envoy-dispatch built from this checkout with production's sign-in settings
// as the copy sets them (manifests/dispatch.yaml: Google's issuer, the run's client, secret and
// domain), on a database of its own, and sends Google's host to loadgen stub-identity as each
// Dispatch pod's host alias does, here through the proxy its HTTPS_PROXY names, which tunnels
// accounts.google.com:443 to the stand-in, whose certificate its SSL_CERT_DIR trusts. The load
// generator's people (signin.People, through setPerson) sign in at the server's own /auth/start and
// /auth/callback, and a replayed read and write of a person are served on the session's cookies:
// the server's code flow, its ID-token check against the stand-in's keys and its cookie check run
// on them. Its negative control is a stand-in at the same host whose token endpoint signs with a
// key its key set does not publish: the server refuses that sign-in, and its person is no one.
//
// It runs from packages/envoy, with DISPATCH_TEST_DATABASE_URL naming the Postgres server the test
// makes its database on (storetest.Open):
//
//	go test -tags e2e -count=1 -run '^TestTheCopysPeopleSignInThroughTheServersOwnCodeAtTheStandIn$' ./loadtest/

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/signin"
)

// serveGoogleStandIn serves a stand-in of Google's issuer over TLS on a loopback port with
// certificate, signing its ID tokens with signer and publishing published's key set. It answers
// the stand-in's address.
func serveGoogleStandIn(t *testing.T, certificate tls.Certificate, signer, published *standInKey) string {
	t.Helper()
	stub := newStubIdentity(stubIdentityGoogleIssuer, testSignInClient, testSignInSecret, testSignInDomain, signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, TLSConfig: &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == stubIdentityKeysPath {
				stubIdentityJSON(w, http.StatusOK, published.set())
				return
			}
			stub.ServeHTTP(w, r)
		})}
	go func() { _ = server.ServeTLS(ln, "", "") }()
	t.Cleanup(func() { _ = server.Close() })
	return ln.Addr().String()
}

// serveGoogleTunnel is an HTTP proxy that tunnels a CONNECT of accounts.google.com:443 to the
// address *to holds and refuses every other, as the copy's Dispatch pods resolve that host to the
// stand-in's Service and no other. It answers the proxy's URL.
func serveGoogleTunnel(t *testing.T, to *atomic.Pointer[string]) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "accounts.google.com:443" {
			http.Error(w, "the copy's Dispatch reaches Google's sign-in host alone", http.StatusForbidden)
			return
		}
		upstream, err := net.Dial("tcp", *to.Load())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		client, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			_ = upstream.Close()
			return
		}
		_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() { _, _ = io.Copy(upstream, client); _ = upstream.Close() }()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
	})}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return "http://" + ln.Addr().String()
}

// startSignInDispatch starts envoy-dispatch built from this checkout on databaseURL with
// production's sign-in settings as the copy sets them, Google's host reached through proxy and the
// stand-in's certificate in certDir trusted, on a loopback port the test holds; it answers its
// base URL once /healthz answers 200.
func startSignInDispatch(t *testing.T, databaseURL, proxy, certDir string) (string, *cmdtest.Process) {
	t.Helper()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-dispatch", Target: "../cmd/dispatch"})
	home := t.TempDir()
	port := cmdtest.HoldPort(t)
	server := exec.Command(binary)
	server.Dir = home
	server.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + databaseURL, "DISPATCH_AGENT_TOKEN=" + rand.Text(), "DISPATCH_NATS_DISABLED=1",
		"DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_PORT=" + strconv.Itoa(port.Port), "DISPATCH_WEB_DIST=" + home,
		"DISPATCH_SIGNIN_ISSUER=" + stubIdentityGoogleIssuer, "DISPATCH_SIGNIN_CLIENT_ID=" + testSignInClient,
		"DISPATCH_SIGNIN_CLIENT_SECRET=" + testSignInSecret, "DISPATCH_SIGNIN_DOMAIN=" + testSignInDomain,
		"HTTPS_PROXY=" + proxy, "SSL_CERT_DIR=" + certDir,
	}
	port.Pass(server, "DISPATCH_LISTEN_FD")
	process := cmdtest.Start(t, "envoy-dispatch", server)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("envoy-dispatch's output:\n%s", process.Output.String())
		}
	})
	base := "http://" + port.Addr
	testwait.Until(t, "envoy-dispatch to answer /healthz", func() (string, bool) {
		select {
		case <-process.Exited:
			t.Fatal("envoy-dispatch exited before it served")
		default:
		}
		response, err := http.Get(base + "/healthz")
		if err != nil {
			return err.Error(), false
		}
		_ = response.Body.Close()
		return response.Status, response.StatusCode == http.StatusOK
	})
	return base, process
}

//nolint:paralleltest // it replaces the package hook people.
func TestTheCopysPeopleSignInThroughTheServersOwnCodeAtTheStandIn(t *testing.T) {
	database := storetest.Open(t)
	key, other := mustStandInKey(t, jose.RS256), mustStandInKey(t, jose.RS256)
	certificate, certPEM, err := standInCertificate([]string{"accounts.google.com", "127.0.0.1"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	certDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(certDir, "cert.pem"), certPEM, 0o644); err != nil {
		t.Fatal(err)
	}
	google := serveGoogleStandIn(t, certificate, key, key)
	var to atomic.Pointer[string]
	to.Store(&google)
	base, process := startSignInDispatch(t, database.Pool.Config().ConnString(), serveGoogleTunnel(t, &to), certDir)

	through, err := signin.Through("https://"+google, certPEM)
	if err != nil {
		t.Fatal(err)
	}
	people = func() (*signin.People, error) { return through, nil }
	t.Cleanup(func() { people = sync.OnceValues(signin.FromEnv) })
	a := newAPI(base, "", 4)
	ctx := t.Context()
	const email = "person-0@" + testSignInDomain

	// The discovery the server runs in the background reaches the stand-in through the tunnel.
	testwait.Until(t, "the server to sign a person in at the stand-in", func() (string, bool) {
		res := a.callMix(ctx, http.MethodGet, "/api/v1/whoami", who{person: "person-0"}, nil, sendOptions{})
		if res.err != nil {
			return res.err.Error(), false
		}
		return strconv.Itoa(res.status) + " " + string(res.body), res.status == http.StatusOK
	})
	res := a.callMix(ctx, http.MethodGet, "/api/v1/whoami", who{person: "person-0"}, nil, sendOptions{})
	var whoami struct{ Kind, Login string }
	if err := json.Unmarshal(res.body, &whoami); err != nil || whoami.Kind != "user" || whoami.Login != email {
		t.Fatalf("a replayed read of person-0 was answered %d %s, want the person %s", res.status, res.body, email)
	}
	if res := a.callMix(ctx, http.MethodPost, "/api/v1/projects", who{person: "person-0"}, map[string]any{"key": "SIGNIN", "name": "Signed in"}, sendOptions{}); !res.ok() {
		t.Fatalf("a replayed write of person-0 was answered %d %s (%v), want 2xx: a session's write carries its origin", res.status, res.body, res.err)
	}
	testwait.Until(t, "the access line of the person's read", func() (string, bool) {
		out := process.Output.String()
		return "no line naming " + email + " as a signed-in person", strings.Contains(out, "caller_kind=user caller="+email)
	})

	// The negative control: Google's host now answers with a token endpoint whose ID tokens no key
	// of its published set verifies, and the server signs nobody in there.
	forged := serveGoogleStandIn(t, certificate, other, key)
	to.Store(&forged)
	refused, err := signin.Through("https://"+forged, certPEM)
	if err != nil {
		t.Fatal(err)
	}
	people = func() (*signin.People, error) { return refused, nil }
	res = a.callMix(ctx, http.MethodGet, "/api/v1/whoami", who{person: "person-1"}, nil, sendOptions{})
	if res.err == nil || !strings.Contains(res.err.Error(), "/auth/callback") || !strings.Contains(res.err.Error(), "502") {
		t.Fatalf("a sign-in whose ID token no published key verifies gave %d %s (%v), want the server's callback refusing it 502", res.status, res.body, res.err)
	}
}
