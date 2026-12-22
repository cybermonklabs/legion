package servicerelay

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	brokertest "github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRelayPresentsTheSessionsCredentialWithAProof(t *testing.T) {
	t.Parallel()
	if os.Getenv("TEST_SRCDIR") != "" && os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		t.Fatal("the Bazel test must start its PostgreSQL service")
	}
	broker := ciphertest.NewRig(t)
	client := newCipherClient(t, broker.URL, broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "relay-fixture-pod"))
	token, err := client.Token(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan *http.Request, 1)
	upstream := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		seen <- r
		w.WriteHeader(http.StatusNoContent)
	})
	relay := startTestRelay(t, upstream, client, trust(upstream))
	resp := request(t, relay+"/v1/saved%2Fmodel?stream=true", nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("relay returned %d, want the upstream's 204", resp.StatusCode)
	}
	got := testwait.Receive(t, "the forwarded request", seen)
	if got.Host != upstream.Listener.Addr().String() || got.RequestURI != "/v1/saved%2Fmodel?stream=true" || got.TLS == nil {
		t.Errorf("relay did not preserve the escaped path and query over TLS to the configured authority")
	}
	if got.Header.Get("Authorization") != "DPoP "+token.AccessToken {
		t.Fatal("upstream did not receive the session's broker token")
	}
	parts := strings.Split(got.Header.Get("DPoP"), ".")
	if len(parts) != 3 {
		t.Fatal("upstream did not receive a compact proof")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal("proof payload is not base64url")
	}
	var claims struct{ HTM, HTU, ATH string }
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal("proof payload is not JSON")
	}
	ath := sha256.Sum256([]byte(token.AccessToken))
	if claims.HTM != http.MethodPost || claims.HTU != upstream.URL+"/v1/saved%2Fmodel" || claims.ATH != base64.RawURLEncoding.EncodeToString(ath[:]) {
		t.Error("proof did not name the upstream method, escaped URL without query, and the session's token hash")
	}
}

func TestTheRelayStripsTheAgentsCredentialHeaders(t *testing.T) {
	t.Parallel()
	seen := make(chan http.Header, 1)
	upstream := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header
		w.WriteHeader(http.StatusNoContent)
	})
	relay := startTestRelay(t, upstream, fakeBrokerClient(t), trust(upstream))
	headers := http.Header{
		"Authorization": {"Bearer old-credential"}, "Proxy-Authorization": {"Basic old-proxy-credential"},
		"X-Api-Key": {"old-api-key"}, "Dpop": {"old-proof"}, "Cookie": {"session=old-cookie"},
		"Content-Type": {"application/json"},
	}
	if resp := request(t, relay+"/v1/messages", headers); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("relay returned %d, want the upstream's 204", resp.StatusCode)
	}
	got := testwait.Receive(t, "the forwarded headers", seen)
	for _, name := range []string{"Proxy-Authorization", "X-Api-Key", "Cookie"} {
		if len(got.Values(name)) != 0 {
			t.Errorf("the upstream received the agent's %s header", name)
		}
	}
	if auth := got.Values("Authorization"); len(auth) != 1 || auth[0] != "DPoP relay-test-token-1" {
		t.Error("the upstream did not receive exactly one Authorization value with the relay's token")
	}
	if dpop := got.Values("DPoP"); len(dpop) != 1 || dpop[0] == "" || dpop[0] == "old-proof" {
		t.Error("the upstream did not receive exactly one DPoP header with a new proof")
	}
	if got.Get("Content-Type") != "application/json" {
		t.Error("the relay stripped Content-Type along with the credential headers")
	}
}

func TestTheRelayDialsOnlyItsUpstream(t *testing.T) {
	t.Parallel()
	var reached atomic.Int32
	upstream := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	other := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		t.Error("the relay's transport dialed an address other than its upstream")
		w.WriteHeader(http.StatusNoContent)
	})
	base := upstreamTransport(parseURL(t, upstream.URL), trust(upstream))
	httpClient := &http.Client{Transport: base}
	t.Cleanup(base.CloseIdleConnections)
	if resp, err := httpClient.Do(newRequest(t, other.URL, nil)); err == nil {
		resp.Body.Close()
		t.Fatal("transport accepted an address other than its upstream")
	}
	if resp, err := httpClient.Do(newRequest(t, upstream.URL, nil)); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	relay := startTestRelay(t, upstream, fakeBrokerClient(t), trust(upstream))
	req := newRequest(t, relay, nil)
	req.URL.Path = "/v1/models"
	req.URL.Opaque = "//" + other.Listener.Addr().String() + "/v1/models"
	req.Host = other.Listener.Addr().String()
	resp, err := newHTTPClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent || reached.Load() != 2 {
		t.Fatalf("absolute-form request did not go to the configured upstream: HTTP %d, %d upstream requests", resp.StatusCode, reached.Load())
	}
}

func TestTheRelayRefusesANonLoopbackListen(t *testing.T) {
	t.Parallel()
	client := fakeBrokerClient(t)
	for _, listen := range []string{"0.0.0.0:0", "[::]:0", ":0", "localhost:0"} {
		if err := Serve(testwait.Context(t), Config{Listen: listen, Upstream: parseURL(t, "https://gateway.example"), Client: client}); err == nil {
			t.Errorf("relay accepted listen address %s, which is not a loopback IP", listen)
		}
	}
}

func TestTheRelayStreams(t *testing.T) {
	t.Parallel()
	const first, last = "data: first\n\n", "data: last\n\n"
	for _, contentType := range []string{"text/event-stream", "text/plain"} {
		t.Run(contentType, func(t *testing.T) {
			release := make(chan struct{})
			upstream := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", contentType)
				w.Header().Set("Content-Length", fmt.Sprint(len(first)+len(last)))
				_, _ = io.WriteString(w, first)
				w.(http.Flusher).Flush()
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
				_, _ = io.WriteString(w, last)
			})
			relay := startTestRelay(t, upstream, fakeBrokerClient(t), trust(upstream))
			resp := request(t, relay+"/v1/messages", nil)
			body := bufio.NewReader(resp.Body)
			if got, err := body.ReadString('\n'); got != "data: first\n" || err != nil {
				t.Fatalf("first event was not delivered before the upstream closed: got %q, %v", got, err)
			}
			close(release)
			if got, err := io.ReadAll(body); string(got) != "\n"+last || err != nil {
				t.Fatalf("rest of stream = %q, %v", got, err)
			}
		})
	}
}

func TestAnInactiveTokenIsDroppedAndTradedAgain(t *testing.T) {
	t.Parallel()
	const inactive = `{"code":"BROKER_TOKEN_NOT_ACTIVE"}`
	var seen atomic.Int32
	upstream := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		n := seen.Add(1)
		if r.Header.Get("Authorization") != fmt.Sprintf("DPoP relay-test-token-%d", n) {
			t.Errorf("request %d did not carry the expected token", n)
		}
		if n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, inactive)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
	})
	relay := startTestRelay(t, upstream, fakeBrokerClient(t), trust(upstream))
	first := request(t, relay+"/v1/traces", nil)
	if body, err := io.ReadAll(first.Body); first.StatusCode != http.StatusUnauthorized || err != nil || string(body) != inactive {
		t.Fatal("the relay did not deliver the upstream's 401 and refusal body unchanged")
	}
	if second := request(t, relay+"/v1/traces", nil); second.StatusCode != http.StatusNoContent || seen.Load() != 2 {
		t.Fatal("the second call did not succeed with a fresh trade, or the relay reissued a rejected call")
	}
}

func TestARelayWithRootsTrustsNoSystemRoot(t *testing.T) {
	t.Parallel()
	upstream := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	client := fakeBrokerClient(t)
	empty := x509.NewCertPool()
	want := empty.Clone()
	if roots := ClientTLS(empty, "127.0.0.1").RootCAs; !roots.Equal(want) || !empty.Equal(want) {
		t.Fatal("ClientTLS added roots outside the supplied pool")
	}
	if resp := request(t, startTestRelay(t, upstream, client, empty), nil); resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("relay without the upstream's root returned %d, want 502", resp.StatusCode)
	}
	if resp := request(t, startTestRelay(t, upstream, client, trust(upstream)), nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("relay with the upstream's root returned %d, want 204", resp.StatusCode)
	}
}

func TestTheDoorsNameIsTrustedOnlyThroughItsCA(t *testing.T) {
	t.Parallel()
	var untrustedRequests atomic.Int32
	untrusted := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		untrustedRequests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	cert, roots := localCertificate(t)
	trusted := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}, cert)
	client := fakeBrokerClient(t)
	if resp := request(t, startTestRelay(t, untrusted, client, roots), nil); resp.StatusCode != http.StatusBadGateway || untrustedRequests.Load() != 0 {
		t.Fatalf("the relay did not refuse the other issuer before sending a request: HTTP %d, %d upstream requests", resp.StatusCode, untrustedRequests.Load())
	}
	if resp := request(t, startTestRelay(t, trusted, client, roots), nil); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("the trusted certificate for the same IP was refused: HTTP %d", resp.StatusCode)
	}
	dialer := tls.Dialer{Config: ClientTLS(roots, "wrong.example")}
	if conn, err := dialer.DialContext(testwait.Context(t), "tcp", trusted.Listener.Addr().String()); err == nil {
		conn.Close()
		t.Error("the trusted certificate was accepted for the wrong hostname")
	}
}

func localCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	now := time.Now()
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign,
	}
	key := brokertest.NewSigningKey(t)
	rootDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafKey := brokertest.NewSigningKey(t)
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, root, &leafKey.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(root)
	return tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}, roots
}

func TestTheRelayRefusesMissingOrPlainHTTPOrigins(t *testing.T) {
	t.Parallel()
	for _, upstream := range []*url.URL{nil, parseURL(t, "http://gateway.example"), parseURL(t, "https://gateway.example/v1")} {
		if err := Serve(testwait.Context(t), Config{Listen: "127.0.0.1:0", Upstream: upstream, Client: fakeBrokerClient(t)}); err == nil {
			t.Errorf("Serve accepted %v instead of requiring an HTTPS origin", upstream)
		}
	}
}

func TestServeReleasesItsListenerWhenCanceled(t *testing.T) {
	t.Parallel()
	host, ports, err := testport.LoopbackPorts(1)
	if err != nil {
		t.Fatal(err)
	}
	addr := net.JoinHostPort(host, fmt.Sprint(ports[0]))
	cfg := Config{Listen: addr, Upstream: parseURL(t, "https://gateway.example"), Client: fakeBrokerClient(t)}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	if err := Serve(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := Serve(ctx, cfg); !testport.AddressInUse(err) {
		t.Fatalf("a second relay should fail synchronously while the first owns the address, got %v", err)
	}
	cancel()
	testwait.Eventually(t, "the canceled relay to release its listener", func() bool {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			return false
		}
		_ = l.Close()
		return true
	})
}

func startTestRelay(t *testing.T, upstream *httptest.Server, client *cipherclient.Client, roots *x509.CertPool) string {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	addr, err := start(ctx, Config{
		Listen: net.JoinHostPort(testport.LoopbackIP().String(), "0"), Upstream: parseURL(t, upstream.URL), Client: client, Roots: roots,
	})
	if err != nil {
		t.Fatal(err)
	}
	return "http://" + addr.String()
}

func parseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func newServer(t *testing.T, useTLS bool, handler http.HandlerFunc, certificates ...tls.Certificate) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(handler)
	if err := s.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	if useTLS {
		// httptest's certificate names 127.0.0.1 and ::1, not the whole loopback block.
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		s.Listener = l
		if len(certificates) != 0 {
			s.TLS = &tls.Config{Certificates: certificates}
		}
		s.StartTLS()
	} else {
		l, err := testport.ListenLoopback()
		if err != nil {
			t.Fatal(err)
		}
		s.Listener = l
		s.Start()
	}
	t.Cleanup(s.Close)
	return s
}

func trust(s *httptest.Server) *x509.CertPool {
	roots := x509.NewCertPool()
	roots.AddCert(s.Certificate())
	return roots
}

func newHTTPClient(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

func request(t *testing.T, target string, headers http.Header) *http.Response {
	t.Helper()
	resp, err := newHTTPClient(t).Do(newRequest(t, target, headers))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func newRequest(t *testing.T, target string, headers http.Header) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, target, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if headers != nil {
		r.Header = headers.Clone()
	}
	return r
}

func fakeBrokerClient(t *testing.T) *cipherclient.Client {
	t.Helper()
	var trades atomic.Int32
	broker := newServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/oauth/token" || r.ParseForm() != nil || r.PostForm.Get("subject_token") != "test-pod" {
			http.Error(w, "unexpected trade", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":"relay-test-token-%d","token_type":"DPoP","expires_in":3600}`, trades.Add(1))
	})
	return newCipherClient(t, broker.URL, "test-pod")
}

func newCipherClient(t *testing.T, brokerURL, subject string) *cipherclient.Client {
	t.Helper()
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(brokerURL), Key: brokertest.NewSigningKey(t), Subject: testSubject(subject),
		NoLauncherCredential: true, HTTP: newHTTPClient(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

type testSubject string

func (s testSubject) Token(context.Context) (string, string, error) {
	return string(s), oauthwire.SubjectTokenTypeKubernetes, nil
}

func (s testSubject) Describe() string { return "relay test subject" }
