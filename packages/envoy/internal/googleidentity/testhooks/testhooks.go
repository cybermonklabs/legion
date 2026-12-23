//go:build cipher_test_backoff

package testhooks

import (
	"time"

	"github.com/sjawhar/envoy/internal/googleidentity"
)

// StretchBoundsForTest raises the metadata client's dial/probe and token deadlines to at least d.
// The tagged agent-secrets binary calls it before its first request when
// AGENT_SECRETS_TEST_PEER_PATIENCE is set. The chain tests can then give their stand-in
// metadata server more time than the production deadlines allow.
func StretchBoundsForTest(d time.Duration) {
	probe, token := googleidentity.BoundsForTest()
	*probe = max(*probe, d)
	*token = max(*token, d)
}
