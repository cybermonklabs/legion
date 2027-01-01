//go:build testhooks

package delivery_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func TestAForwardMergeWorkerHTTPErrorDoesNotExposeAClippedCredential(t *testing.T) {
	t.Parallel()
	const token = "ghs_boundary_fixture_credential_must_not_be_returned"
	githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
		baseSHA: strings.Repeat("a", 40), mintedToken: token,
	})
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, strings.Repeat("x", 512-len(token)/2)+token)
	}))
	testcleanup.Add(t, worker.Close)
	handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, nil), true)
	response := apitest.AgentRequest(t, handler, http.MethodGet,
		forwardMergePath("acme", "widgets", "main", strings.Repeat("1", 40), strings.Repeat("2", 40)), nil, "agent-token")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d, want a not-read response", response.Code)
	}
	got := apitest.DecodeStrict[delivery.ForwardMergesResponseForTest](t, response)
	if got.Read || got.Reason == "" {
		t.Fatal("worker HTTP error did not produce a not-read reason")
	}
	if strings.Contains(got.Reason, token[:len(token)/2]) {
		t.Fatal("forward-merge response exposed a credential fragment clipped from the worker HTTP error")
	}
}
