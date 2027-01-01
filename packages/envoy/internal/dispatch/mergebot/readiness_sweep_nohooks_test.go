//go:build !testhooks

package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func sweepGitHubReadiness(t *testing.T, _ *delivery.WindowReconcile) error {
	t.Helper()
	t.Skip("UNKNOWN: one sweep of the readiness reader needs -tags testhooks, so no query of it was read")
	return nil
}
