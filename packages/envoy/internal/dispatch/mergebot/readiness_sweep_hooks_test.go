//go:build testhooks

package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// sweepGitHubReadiness runs one sweep of the readiness reader r.
func sweepGitHubReadiness(t *testing.T, r *delivery.WindowReconcile) error {
	t.Helper()
	return r.SweepGitHubReadinessForTest(t.Context())
}
