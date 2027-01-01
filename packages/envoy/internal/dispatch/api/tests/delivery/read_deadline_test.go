//go:build testhooks

package delivery_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

func TestAForwardMergeReadWhoseWorkerDoesNotAnswerEndsAtItsDeclaredBound(t *testing.T) {
	t.Parallel()
	const declared = 2 * apitest.ApiReadBound
	githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{baseSHA: strings.Repeat("a", 40), mintedToken: "ghs_forward_merge_token"})
	release := make(chan struct{})
	ended := make(chan error, 1)
	silent := roundtrip.Func(func(r *http.Request) (*http.Response, error) {
		select {
		case <-r.Context().Done():
			ended <- context.Cause(r.Context())
			return nil, r.Context().Err()
		case <-release:
			return nil, errors.New("the test ended before the worker request")
		}
	})
	logged, logger := apitest.ServerLog()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Logger: logger, GithubAPIBase: githubURL,
		ConflictWorker: conflicts.NewClient("http://conflict-worker.invalid", &http.Client{Transport: silent}),
		App:            &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)},
	})
	served.ForwardMergeReadBound = declared
	server, _ := apitest.AnswerSocketServer(t, handler, httpanswer.Options{Bounds: httpanswer.Bounds{Read: apitest.ApiReadBound}, Logger: logger})
	testcleanup.Add(t, func() { close(release) })
	path := forwardMergePath("acme", "widgets", "main", strings.Repeat("1", 40), strings.Repeat("2", 40))
	answer := apitest.ReadThroughBoundary(t, server, http.MethodGet, path)
	apitest.RequireReadTimeoutAnswer(t, answer, declared, false)
	select {
	case cause := <-ended:
		if !errors.Is(cause, accesslog.ErrReadDeadline) {
			t.Errorf("the worker request ended with %v, want the read deadline", cause)
		}
	case <-time.After(time.Second):
		t.Error("the worker request was still open a second after the 503")
	}
	apitest.RequireReadDeadlineLine(t, apitest.AccessLineOf(t, logged, http.MethodGet, "/api/v2/repositories/{owner}/{repo}/forward-merge"))
}
