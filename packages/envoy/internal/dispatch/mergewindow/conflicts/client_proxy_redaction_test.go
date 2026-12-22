package conflicts_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// A request's proxy URL carries the proxy's password, a credential apart from the fetch token, so
// no error of the client prints it: not where the worker's refusal echoes the request, and not
// where it falls across the end of the part of a long refusal the client keeps. The control is the
// "[redacted]" each error shows where the password was.
func TestTheClientKeepsTheProxyPasswordOutOfItsErrors(t *testing.T) {
	t.Parallel()
	const token = "ghs_fetch_token_apart_0123456789"
	const password = "agent-secrets-placeholder-proxyonly0123456789abcdef"
	proxy := &conflicts.Proxy{URL: "http://agent-secrets:" + password + "@proxy.test:3128", CA: "unread"}
	sha := strings.Repeat("a", 40)
	for _, padding := range []int{0, 490} {
		worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprintf(w, "%s%s refused %s", strings.Repeat("x", padding), password, body)
		}))
		t.Cleanup(worker.Close)
		client := conflicts.NewClient(worker.URL, worker.Client())
		for name, call := range map[string]func() error{
			"stage": func() error {
				_, err := client.Stage(t.Context(), conflicts.StageRequest{Repo: "o/r", Token: token, Base: sha, Push: true, Proxy: proxy})
				return err
			},
			"delete": func() error {
				return client.DeleteStagingRefs(t.Context(), conflicts.DeleteRefsRequest{Repo: "o/r", Token: token, Proxy: proxy})
			},
			"forward merges": func() error {
				_, err := client.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{Repo: "o/r", FetchToken: token, Base: sha,
					Pairs: []conflicts.ForwardMergePair{{From: sha, To: sha}}, Proxy: proxy})
				return err
			},
		} {
			err := call()
			if err == nil {
				t.Fatalf("%s at padding %d: the worker's refusal is no error", name, padding)
			}
			if strings.Contains(err.Error(), password[:20]) || strings.Contains(err.Error(), token) {
				t.Errorf("%s at padding %d: the error prints a credential: %v", name, padding, err)
			}
			if !strings.Contains(err.Error(), "[redacted]") {
				t.Errorf("%s at padding %d: the error shows no redaction, so the echo was not exercised: %v", name, padding, err)
			}
		}
	}
}
