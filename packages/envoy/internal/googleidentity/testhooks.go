//go:build cipher_test_backoff

package googleidentity

import "time"

// StretchBoundsForTest raises every bound the reads here hold to at least d: the dial's and the
// probe's (ProbeTimeout) and a token read's (TokenTimeout). The build tag keeps this file out of
// every build but agent-secrets' test-only one (cmd/cipher's backoff_test_hook.go, Bazel's
// //packages/envoy/cmd/cipher:cipher_test_backoff), which calls it before the program asks
// anything, where a test sets AGENT_SECRETS_TEST_PEER_PATIENCE. Such a test runs a stand-in
// metadata server inside its own process, which a loaded machine can leave unscheduled past
// production's 1.5 s, so the test gives the reads a budget it chose and a late answer from its
// stand-in does not read as no metadata server. An untagged build has no such function
// (TestTheTestHooksAreOnlyInTheTaggedBuild), and this package's own tests read the production
// bounds.
func StretchBoundsForTest(d time.Duration) {
	probeTimeout = max(probeTimeout, d)
	tokenTimeout = max(tokenTimeout, d)
}
