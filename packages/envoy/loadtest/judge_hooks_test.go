//go:build testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apigithub "github.com/sjawhar/envoy/internal/dispatch/api/github"
)

// The per-read judge reads the server's count of its GitHub calls, and the caller kind its results
// read tags them with, by the names the server gives them, so a renamed counter or kind fails here
// rather than leaving results.github_requests_per_read unmeasured, or at 0, on every run.
func TestThePerReadCounterAndCallerAreTheServers(t *testing.T) {
	t.Parallel()
	for _, name := range []struct{ judged, server string }{
		{githubRequestsMetric, apigithub.GitHubRequestsMetricForTest},
		{githubResultsCaller, checkkit.ResultsCaller},
	} {
		if name.judged != name.server {
			t.Errorf("the judge reads %q, and the server names it %q", name.judged, name.server)
		}
	}
}
