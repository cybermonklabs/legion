// Package sessiontiming holds the timings of Envoy session registration, for a caller outside
// this module: the interval at which a pane's pi-envoy plugin refreshes its listener
// registration, how long a session's last registration keeps it live to the listener, the
// claim-staleness duration the daemon reads for its notice resend schedule (noticeReholdDelays),
// and one listener call's attempts, per-attempt timeout and retry delay.
//
// It exists because the Legion daemon (packages/daemon, module
// github.com/sjawhar/legion/daemon) is a Go module of its own, and Go's internal rule bars it
// from github.com/sjawhar/envoy/internal/contracts, where these numbers are generated from
// packages/contracts. This package is the one public door onto them, so the daemon reads the
// generated values rather than keeping copies of its own.
//
// No package of the envoy module imports this one: an envoy package that needs one of these
// numbers reads internal/contracts directly.
package sessiontiming

import "github.com/sjawhar/envoy/internal/contracts"

// Heartbeat is how often a pane refreshes its registration, LiveWindow how long a session's last
// registration keeps it live to the listener, and ClaimStale the claim-staleness duration the
// daemon reads for its notice resend schedule (noticeReholdDelays). Listener freshness instead
// comes from session.StateOf (packages/envoy/internal/session/state.go) with the session
// registry's live/gone windows.
// CallTimeout is how long one listener call attempt waits, CallRetryDelay the longest pause before
// the next attempt, which envoy-client draws uniformly from half of it to all of it, and
// CallAttempts how many attempts one call makes. Each is the generated contracts constant itself,
// shared across module boundaries. The daemon's own code reads the first three. The three call
// numbers are read only by tests of that module: the test that holds the rule - three refreshes and
// one whole call strictly inside the live window
// (packages/daemon/internal/daemon/session_timing_test.go) - the idle rig's role process,
// which pauses the whole CallRetryDelay before it makes a registration call again (postListener in
// packages/daemon/internal/daemon/idle_rig_agent_test.go), and the role publishers' live rig's
// control service, which pauses the whole CallRetryDelay before it registers a session again and
// keeps CallTimeout, one attempt's time, inside its deadline (rpControl.register in
// packages/daemon/internal/daemon/role_publishers_live_test.go); no production code reads them.
const (
	Heartbeat      = contracts.SessionHeartbeat
	LiveWindow     = contracts.SessionLiveWindow
	ClaimStale     = contracts.SessionClaimStale
	CallTimeout    = contracts.ListenerCallTimeout
	CallRetryDelay = contracts.ListenerCallRetryDelay
	CallAttempts   = contracts.ListenerCallAttempts
)
