//go:build testhooks

package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func sweepGitHubReadiness(t *testing.T, r *delivery.WindowReconcile) error {
	t.Helper()
	return r.SweepGitHubReadinessForTest(t.Context())
}
