package googleidentity

import "time"

// StretchBoundsForTest raises every bound the reads here hold to at least d: the dial's and the
// probe's (ProbeTimeout) and a token read's (TokenTimeout). Only agent-secrets' test-only build
// calls it (cmd/cipher's backoff_test_hook.go, build tag cipher_test_backoff), before the program
// asks anything, where a test sets AGENT_SECRETS_TEST_PROBE_PATIENCE. Such a test runs a stand-in
// metadata server inside its own process, which a loaded machine can leave unscheduled past
// production's 1.5 s, so the test gives the reads a budget it chose and a late answer from its
// stand-in does not read as no metadata server. A deployment's build has no caller, and this
// package's own tests read the production bounds.
func StretchBoundsForTest(d time.Duration) {
	probeTimeout = max(probeTimeout, d)
	tokenTimeout = max(tokenTimeout, d)
}
