package brokertokens

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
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
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer r.Body.Close()
				if r.Method != http.MethodPost || r.URL.Host != "api.example.test" {
					t.Errorf("proxy got %s %s, want the original POST to api.example.test", r.Method, r.URL.Host)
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
			t.Cleanup(proxy.Close)
			proxyURL, err := url.Parse(proxy.URL)
			require.NoError(t, err)
			client := (&Client{}).HTTPClient()
			t.Cleanup(client.CloseIdleConnections)
			ctx := WithGrant(t.Context(), Grant{proxy: proxyURL})
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://api.example.test/status", strings.NewReader(payload))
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
