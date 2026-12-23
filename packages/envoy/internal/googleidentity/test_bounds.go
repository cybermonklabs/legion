//go:build cipher_test_backoff

package googleidentity

import "time"

// BoundsForTest returns the dial/probe and token bounds. Only the tagged agent-secrets test
// binary uses them, during startup before any metadata request.
func BoundsForTest() (probe, token *time.Duration) {
	return &probeTimeout, &tokenTimeout
}
