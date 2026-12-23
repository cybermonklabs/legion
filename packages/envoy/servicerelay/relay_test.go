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
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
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

	"github.com/go-jose/go-jose/v4"
	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	brokertest "github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testport/testloopback"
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
	proof, err := jose.ParseSignedCompact(got.Header.Get("DPoP"), []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatal("upstream did not receive a compact ES256 proof")
	}
	payload, err := proof.Verify(&client.Key().PublicKey)
	if err != nil {
		t.Fatal("the relay's proof was not signed by the session's key")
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
		"Forwarded": {"for=192.0.2.7"}, "X-Forwarded-For": {"192.0.2.7"},
		"X-Forwarded-Host": {"caller.example"}, "X-Forwarded-Proto": {"https"},
		"Content-Type":      {"application/json"},
		"X-Litellm-Api-Key": {"old-gateway-key"}, "Api-Key": {"old-key"}, "X-Goog-Api-Key": {"old-google-key"},
		"Ocp-Apim-Subscription-Key": {"old-subscription-key"},
	}
	if resp := request(t, relay+"/v1/messages", headers); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("relay returned %d, want the upstream's 204", resp.StatusCode)
	}
	got := testwait.Receive(t, "the forwarded headers", seen)
	for _, name := range []string{
		"Proxy-Authorization", "X-Api-Key", "Cookie", "Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
		"X-Litellm-Api-Key", "Api-Key", "X-Goog-Api-Key", "Ocp-Apim-Subscription-Key",
	} {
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
	for _, tc := range []struct {
		name, refusal string
		refresh       bool
	}{
		{"top-level code", `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"credential ended"}`, true},
		{"gateway marker with details", `{"error":{"message":"BROKER_TOKEN_NOT_ACTIVE: credential ended","type":"auth_error","param":"None","code":"401"}}`, true},
		{"gateway exact marker", `{"error":{"message":"BROKER_TOKEN_NOT_ACTIVE"}}`, true},
		{"gateway detail object", `{"error":{"message":{"code":"BROKER_TOKEN_NOT_ACTIVE","message":"credential ended"}}}`, true},
		{"gateway longer code", `{"error":{"message":"BROKER_TOKEN_NOT_ACTIVE_YET: try later"}}`, false},
		{"gateway other code", `{"error":{"message":"INVALID_PROOF: expected token was not BROKER_TOKEN_NOT_ACTIVE"}}`, false},
		{"gateway detail object with another code", `{"error":{"message":{"code":"INVALID_PROOF","message":"not BROKER_TOKEN_NOT_ACTIVE"}}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen atomic.Int32
			upstream := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
				n := seen.Add(1)
				want := 1
				if n == 2 && tc.refresh {
					want = 2
				}
				if r.Header.Get("Authorization") != fmt.Sprintf("DPoP relay-test-token-%d", want) {
					t.Errorf("request %d did not carry the expected token", n)
				}
				if n == 1 {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, tc.refusal)
				} else {
					w.WriteHeader(http.StatusNoContent)
				}
			})
			var logs logtest.Recorder
			relay := startTestRelay(t, upstream, fakeBrokerClient(t, slog.New(&logs)), trust(upstream))
			first := request(t, relay+"/v1/traces?fixture-private-query=fixture-value", nil)
			if body, err := io.ReadAll(first.Body); first.StatusCode != http.StatusUnauthorized || err != nil || string(body) != tc.refusal {
				t.Fatal("the relay did not deliver the upstream's 401 and refusal body unchanged")
			}
			if second := request(t, relay+"/v1/traces", nil); second.StatusCode != http.StatusNoContent || seen.Load() != 2 {
				t.Fatal("the second call did not succeed, or the relay reissued a rejected call")
			}
			var refused bool
			for _, record := range logs.Records() {
				record.Attrs(func(a slog.Attr) bool {
					if strings.Contains(a.Value.String(), "fixture-private-query") {
						t.Error("the token transport logged a request query")
					}
					if a.Key == "code" && a.Value.String() == "BROKER_TOKEN_NOT_ACTIVE" {
						refused = true
					}
					return true
				})
			}
			if refused != tc.refresh {
				t.Errorf("token refusal was logged: %t, want %t", refused, tc.refresh)
			}
		})
	}
}

func TestTheDefaultTokenTransportDoesNotUseGatewayRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body string }{
		{"nested marker alone", `{"error":{"message":"BROKER_TOKEN_NOT_ACTIVE: credential ended"}}`},
		{"nested marker with a different native code", `{"code":"RESOURCE_DENIED","error":{"message":{"code":"BROKER_TOKEN_NOT_ACTIVE"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen atomic.Int32
			service := newServer(t, true, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "DPoP relay-test-token-1" {
					t.Error("the default transport evicted the token for a gateway-only refusal")
				}
				if seen.Add(1) == 1 {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			})
			client := &http.Client{Transport: cipherclient.NewTokenTransport(fakeBrokerClient(t), service.Client().Transport)}
			for _, status := range []int{http.StatusUnauthorized, http.StatusNoContent} {
				resp, err := client.Do(newRequest(t, service.URL, nil))
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != status || err != nil || (status == http.StatusUnauthorized && string(body) != tc.body) {
					t.Fatalf("default transport did not return the expected response status %d and body", status)
				}
			}
			if n := seen.Load(); n != 2 {
				t.Fatalf("default transport sent %d requests, want 2", n)
			}
		})
	}
}

func TestTheRelayReportsForwardingFailuresWithoutLoggingCredentials(t *testing.T) {
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	upstream := newServer(t, true, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("a failed connection or token trade must not reach the upstream handler")
		w.WriteHeader(http.StatusNoContent)
	})
	t.Run("untrusted certificate", func(t *testing.T) {
		relay := startTestRelay(t, upstream, fakeBrokerClient(t), x509.NewCertPool())
		resp := request(t, relay, nil)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("relay returned %d, want 502", resp.StatusCode)
		}
		requireForwardFailure(t, &logs, 1, upstream.Listener.Addr().String(), "upstream_certificate_invalid")
	})
	for i, tc := range []struct{ sent, want string }{
		{"invalid_grant", "cipher_trade_refused:invalid_grant"},
		{"fixture-private-code", "cipher_trade_refused"},
	} {
		t.Run(tc.sent, func(t *testing.T) {
			broker := newServer(t, false, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"error":%q,"error_description":"fixture-private-description"}`, tc.sent)
			})
			relay := startTestRelay(t, upstream, newCipherClient(t, broker.URL, "fixture-test-pod"), trust(upstream))
			resp := request(t, relay, nil)
			if resp.StatusCode != http.StatusBadGateway {
				t.Fatalf("relay returned %d, want 502", resp.StatusCode)
			}
			requireForwardFailure(t, &logs, i+2, upstream.Listener.Addr().String(), tc.want)
			body, err := io.ReadAll(resp.Body)
			if err != nil || !strings.Contains(string(body), tc.want) || strings.Contains(string(body), "fixture-private-") {
				t.Fatal("the relay must return the classified refusal, not the broker's raw response")
			}
		})
	}
	t.Run("untrusted Cipher certificate", func(t *testing.T) {
		broker := newServer(t, true, func(w http.ResponseWriter, _ *http.Request) {
			t.Error("the client sent a request to an untrusted Cipher server")
			w.WriteHeader(http.StatusNoContent)
		})
		relay := startTestRelay(t, upstream, newCipherClient(t, broker.URL, "fixture-test-pod"), trust(upstream))
		resp := request(t, relay, nil)
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("relay returned %d, want 502", resp.StatusCode)
		}
		requireForwardFailure(t, &logs, 4, upstream.Listener.Addr().String(), "cipher_certificate_invalid")
	})
	t.Run("unreachable Cipher", func(t *testing.T) {
		broker := "http://" + testport.Refused(t)
		relay := startTestRelay(t, upstream, newCipherClient(t, broker, "fixture-test-pod"), trust(upstream))
		resp := request(t, relay, nil)
		if body, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "cipher_unreachable") {
			t.Fatal("an unreachable broker must return 502 with the Cipher failure code")
		}
		requireForwardFailure(t, &logs, 5, upstream.Listener.Addr().String(), "cipher_unreachable")
	})
}

func requireForwardFailure(t *testing.T, logs *logtest.Recorder, count int, upstream, code string) {
	t.Helper()
	records := logs.Records()
	if len(records) != count {
		t.Fatalf("got %d log records, want %d", len(records), count)
	}
	record := records[count-1]
	want := map[string]string{"upstream": upstream, "code": code}
	if record.Level != slog.LevelWarn || record.Message != "service relay could not forward the request" || record.NumAttrs() != len(want) {
		t.Fatalf("expected a forwarding warning with only the configured upstream and a fixed code, got level %s with %d attributes", record.Level, record.NumAttrs())
	}
	record.Attrs(func(attr slog.Attr) bool {
		if expected, ok := want[attr.Key]; !ok || attr.Value.Kind() != slog.KindString || attr.Value.String() != expected {
			t.Error("the forwarding warning did not contain the expected fixed attributes")
		}
		delete(want, attr.Key)
		return true
	})
}

func TestTheRelayDoesNotWarnAfterCallerCancellation(t *testing.T) {
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	reached := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	upstream := newServer(t, true, func(_ http.ResponseWriter, _ *http.Request) {
		close(reached)
		<-release
	})
	origin := parseURL(t, upstream.URL)
	transport := upstreamTransport(origin, trust(upstream))
	t.Cleanup(transport.CloseIdleConnections)
	proxy := newRelayProxy(*origin, cipherclient.NewTokenTransport(fakeBrokerClient(t), transport), log.New(io.Discard, "", 0))
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/models", nil)
	var resp httptest.ResponseRecorder
	done := make(chan any, 1)
	go func() {
		defer func() { done <- recover() }()
		proxy.ServeHTTP(&resp, req)
	}()
	testwait.Receive(t, "the request to reach the upstream", reached)
	cancel()
	if abort := testwait.Receive(t, "the relay to stop handling the canceled request", done); abort != http.ErrAbortHandler {
		t.Fatal("the relay did not abort the HTTP response after the caller left")
	}
	if resp.Code != 0 {
		t.Fatalf("canceled forwarding wrote status %d after the caller left", resp.Code)
	}
	if records := logs.Records(); len(records) != 0 {
		t.Errorf("relay logged %d records for a canceled caller, want none", len(records))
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
	} else if _, ok := errors.AsType[x509.HostnameError](err); !ok {
		t.Fatalf("wrong hostname should fail certificate name verification, not a different check: %T", err)
	}
	dialer.Config = ClientTLS(roots, "door.example")
	conn, err := dialer.DialContext(testwait.Context(t), "tcp", trusted.Listener.Addr().String())
	if err != nil {
		t.Fatalf("the trusted certificate was refused for its own name: %v", err)
	}
	conn.Close()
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
		DNSNames: []string{"door.example"},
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
	host, ports, err := testloopback.LoopbackPorts(1)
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
	if err := Serve(ctx, cfg); !testloopback.AddressInUse(err) {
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
		Listen: net.JoinHostPort(testloopback.LoopbackIP().String(), "0"), Upstream: parseURL(t, upstream.URL), Client: client, Roots: roots,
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
		l, err := testloopback.ListenLoopback()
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

func fakeBrokerClient(t *testing.T, logger ...*slog.Logger) *cipherclient.Client {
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
	return newCipherClient(t, broker.URL, "test-pod", logger...)
}

func newCipherClient(t *testing.T, brokerURL, subject string, logger ...*slog.Logger) *cipherclient.Client {
	t.Helper()
	cfg := cipherclient.Config{
		BrokerURL: cipheraddr.New(brokerURL), Key: brokertest.NewSigningKey(t), Subject: testSubject(subject),
		NoLauncherCredential: true, HTTP: newHTTPClient(t),
	}
	if len(logger) != 0 {
		cfg.Log = logger[0]
	}
	client, err := cipherclient.New(cfg)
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
