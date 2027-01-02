package brokertokens

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/dispatch/sendgate"
)

func TestPolicyStaleProxyReplaysOnlyUnforwardedRequests(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, code, forwarded string
		bodyReplayable        bool
		want                  int
	}{
		{"unforwarded", "POLICY_STALE", "false", true, http.StatusOK},
		{"possibly forwarded", "POLICY_STALE", "unknown", true, http.StatusServiceUnavailable},
		{"upstream 503", "", "true", true, http.StatusServiceUnavailable},
		{"other broker 503", "GRANT_UNREADABLE", "false", true, http.StatusServiceUnavailable},
		{"streaming request", "POLICY_STALE", "false", false, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			var calls atomic.Int32
			var mu sync.Mutex
			var staleAt time.Time
			var firstConnection string
			const payload = `{"state":"success"}`
			tlsProxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer r.Body.Close()
				if r.Method != http.MethodPost || r.URL.Path != "/status" {
					t.Errorf("proxy got %s %s, want the original POST to /status", r.Method, r.URL.Path)
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || string(body) != payload {
					t.Errorf("proxy did not get the original request body: %v", err)
				}
				mu.Lock()
				defer mu.Unlock()
				if calls.Add(1) == 1 {
					staleAt, firstConnection = time.Now(), r.RemoteAddr
					w.Header().Set("Cipher-Proxy-Code", row.code)
					w.Header().Set("Cipher-Proxy-Forwarded", row.forwarded)
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = io.WriteString(w, "fixture proxy refusal\n")
					return
				}
				if time.Since(staleAt) < time.Second || r.RemoteAddr == firstConnection {
					t.Error("retry did not wait for Retry-After or used the stale connection again")
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(tlsProxy.Close)
			proxyURL := testConnectProxy(t, tlsProxy.Listener.Addr().String())
			roots := x509.NewCertPool()
			roots.AddCert(tlsProxy.Certificate())
			client := (&Client{roots: roots}).HTTPClient()
			t.Cleanup(client.CloseIdleConnections)
			ctx := WithGrant(t.Context(), Grant{proxy: proxyURL})
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, tlsProxy.URL+"/status", strings.NewReader(payload))
			require.NoError(t, err)
			if !row.bodyReplayable {
				request.GetBody = nil
			}
			response, err := client.Do(request)
			require.NoError(t, err)
			defer response.Body.Close()
			if row.want == http.StatusServiceUnavailable {
				body, err := io.ReadAll(response.Body)
				require.NoError(t, err)
				require.Equal(t, "fixture proxy refusal\n", string(body), "do not consume another 503's body")
				require.EqualValues(t, 1, calls.Load())
			}
			require.Equal(t, row.want, response.StatusCode)
			if row.want == http.StatusOK {
				require.EqualValues(t, 2, calls.Load())
			}
		})
	}
}

func testConnectProxy(t *testing.T, address string) *url.URL {
	t.Helper()
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != address {
			t.Errorf("proxy got %s %s, want CONNECT to the TLS fixture", r.Method, r.Host)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		upstream, err := net.Dial("tcp", address)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if _, err := buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || buf.Flush() != nil {
			t.Error("could not acknowledge CONNECT")
			return
		}
		go func() {
			_, _ = io.Copy(upstream, buf)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(conn, upstream)
	}))
	t.Cleanup(front.Close)
	u, err := url.Parse(front.URL)
	require.NoError(t, err)
	return u
}

func TestPolicyStaleProxyDoesNotRetryPlainHTTP(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) > 1 {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Cipher-Proxy-Code", "POLICY_STALE")
		w.Header().Set("Cipher-Proxy-Forwarded", "false")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	client := (&Client{}).HTTPClient()
	t.Cleanup(client.CloseIdleConnections)
	ctx := WithGrant(t.Context(), Grant{proxy: proxyURL})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://api.example.test/status", strings.NewReader("request"))
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	require.EqualValues(t, 1, calls.Load())
}

func TestPolicyStaleProxyRetriesTunnelRefusal(t *testing.T) {
	t.Parallel()
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			t.Errorf("got %s instead of CONNECT", r.Method)
		}
		if connects.Add(1) == 1 {
			w.Header().Set("Cipher-Proxy-Code", "POLICY_STALE")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Cipher-Proxy-Code", "GRANT_NOT_LIVE")
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	t.Cleanup(proxy.Close)
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	client := (&Client{}).HTTPClient()
	t.Cleanup(client.CloseIdleConnections)
	ctx := WithGrant(t.Context(), Grant{proxy: proxyURL})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.test/", nil)
	require.NoError(t, err)
	_, err = client.Do(req)
	var refusal *TunnelRefused
	require.ErrorAs(t, err, &refusal)
	require.Equal(t, http.StatusProxyAuthRequired, refusal.Status)
	require.Equal(t, "GRANT_NOT_LIVE", refusal.Code)
	require.EqualValues(t, 2, connects.Load())
}

// TestPolicyStaleProxyChecksTheSendGateBeforeEachAttempt sends a write whose first attempt the
// airlock proxy refuses with 503 POLICY_STALE before it forwards it. The write's send gate reads
// whether an operator stopped the landings. The stop is in place before the write, or the test's
// stand-in for the transport's wait puts it in place during the wait and lets the wait end at once.
// The control's stop never comes, and the gate allows both attempts.
//
// Fails where the transport sends an attempt without asking the gate after its wait, so that a stop
// committed while the transport waits to try again lets the write go.
func TestPolicyStaleProxyChecksTheSendGateBeforeEachAttempt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                   string
		stopBefore, stopInWait bool
		calls, checks, waits   int
	}{
		{"a stop before the write", true, false, 0, 1, 0},
		{"a stop during the wait", false, true, 1, 2, 1},
		{"control: no stop", false, false, 2, 2, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			tlsProxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer r.Body.Close()
				if calls.Add(1) == 1 {
					w.Header().Set("Cipher-Proxy-Code", "POLICY_STALE")
					w.Header().Set("Cipher-Proxy-Forwarded", "false")
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(tlsProxy.Close)
			roots := x509.NewCertPool()
			roots.AddCert(tlsProxy.Certificate())
			client := (&Client{roots: roots}).HTTPClient()
			t.Cleanup(client.CloseIdleConnections)
			var stopped atomic.Bool
			stopped.Store(row.stopBefore)
			var waits atomic.Int32
			client.Transport.(*policyProxyTransport).wait = func(ctx context.Context, _ time.Duration) error {
				waits.Add(1)
				if row.stopInWait {
					stopped.Store(true)
				}
				return ctx.Err()
			}
			refusal := errors.New("an operator stopped the landings")
			var checks atomic.Int32
			ctx := sendgate.With(WithGrant(t.Context(), Grant{proxy: testConnectProxy(t, tlsProxy.Listener.Addr().String())}), func(context.Context) error {
				checks.Add(1)
				if stopped.Load() {
					return refusal
				}
				return nil
			})
			request, err := http.NewRequestWithContext(ctx, http.MethodPut, tlsProxy.URL+"/repos/acme/widgets/pulls/7/merge", strings.NewReader(`{"sha":"head"}`))
			require.NoError(t, err)
			response, err := client.Do(request)
			if !row.stopBefore && !row.stopInWait {
				require.NoError(t, err)
				defer response.Body.Close()
				require.Equal(t, http.StatusOK, response.StatusCode)
			} else {
				var refused *sendgate.Refused
				require.ErrorAs(t, err, &refused)
				require.ErrorIs(t, err, refusal)
			}
			require.EqualValues(t, row.calls, calls.Load(), "the attempts that reached the airlock proxy")
			require.EqualValues(t, row.checks, checks.Load(), "the gate's checks")
			require.EqualValues(t, row.waits, waits.Load(), "the transport's waits")
		})
	}
}

// TestPolicyProxySendsAGatedWriteOnANewConnection sends a request and then a second one through the
// same client. A second request whose context carries a send gate arrives on a new connection. On a
// new connection Go's transport does not send the request again by itself, so each attempt that
// reaches the airlock proxy follows a check of the gate. The control, with no gate, arrives on the
// connection of the first request.
//
// Fails where the transport sends a gated write on a connection that it used before: there, when the
// connection fails before the write's first byte, Go's transport sends the write again inside the
// same attempt, with no check, and a stop committed in between lets it go.
func TestPolicyProxySendsAGatedWriteOnANewConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		gated bool
	}{
		{"a gated write", true},
		{"control: a request with no gate", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var connections []string
			tlsProxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				mu.Lock()
				connections = append(connections, r.RemoteAddr)
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(tlsProxy.Close)
			roots := x509.NewCertPool()
			roots.AddCert(tlsProxy.Certificate())
			client := (&Client{roots: roots}).HTTPClient()
			t.Cleanup(client.CloseIdleConnections)
			ctx := WithGrant(t.Context(), Grant{proxy: testConnectProxy(t, tlsProxy.Listener.Addr().String())})
			send := func(ctx context.Context) {
				request, err := http.NewRequestWithContext(ctx, http.MethodPut, tlsProxy.URL+"/repos/acme/widgets/pulls/7/merge", strings.NewReader(`{"sha":"head"}`))
				require.NoError(t, err)
				response, err := client.Do(request)
				require.NoError(t, err)
				_, _ = io.Copy(io.Discard, response.Body)
				require.NoError(t, response.Body.Close())
				require.Equal(t, http.StatusOK, response.StatusCode)
			}
			send(ctx)
			second := ctx
			if row.gated {
				second = sendgate.With(ctx, func(context.Context) error { return nil })
			}
			send(second)
			mu.Lock()
			defer mu.Unlock()
			require.Len(t, connections, 2)
			require.Equal(t, !row.gated, connections[0] == connections[1], "the second request arrived on the first request's connection: %v", connections)
		})
	}
}
