// Package sessiontiming holds the timings of Envoy session registration, for a caller outside
// this module: the interval at which a pane's pi-envoy plugin refreshes its listener
// registration, how long a session's last registration keeps it live to the listener, the
// shared claim-staleness duration, and one listener call's attempts, per-attempt timeout and retry
// delay.
//
// It exists because the Legion daemon (packages/daemon, module
// github.com/sjawhar/legion/daemon) is a Go module of its own, and Go's internal rule bars it
// from github.com/sjawhar/envoy/internal/contracts, where these numbers are generated from
// packages/contracts. This package is the one public door onto them, so the daemon's tests read the
// generated values rather than keeping copies of their own.
//
// No package of the envoy module imports this one: an envoy package that needs one of these
// numbers reads internal/contracts directly.
package sessiontiming

import "github.com/sjawhar/envoy/internal/contracts"

// Heartbeat is how often a pane refreshes its registration, LiveWindow how long a session's last
// registration keeps it live to the listener, and ClaimStale is the shared claim-staleness
// duration exported for a caller outside this module. Listener freshness instead comes from
// session.StateOf (packages/envoy/internal/session/state.go) with the session registry's live/gone
// windows. CallTimeout is how long one listener call attempt waits, CallRetryDelay the longest
// pause before the next attempt, which envoy-client draws uniformly from half of it to all of it,
// and CallAttempts how many attempts one call makes. Each is the generated contracts constant
// itself. No production code of this repository reads them.
// Tests of the daemon's module read all but ClaimStale: the test that holds the rule - three
// refreshes and one whole call strictly inside the live window
// (packages/daemon/internal/daemon/session_timing_test.go) - reads Heartbeat, LiveWindow and the
// three call numbers, and the idle rig's role process pauses the whole CallRetryDelay before it
// makes a registration call again (postListener in
// packages/daemon/internal/daemon/idle_rig_agent_test.go).
const (
	Heartbeat      = contracts.SessionHeartbeat
	LiveWindow     = contracts.SessionLiveWindow
	ClaimStale     = contracts.SessionClaimStale
	CallTimeout    = contracts.ListenerCallTimeout
	CallRetryDelay = contracts.ListenerCallRetryDelay
	CallAttempts   = contracts.ListenerCallAttempts
)
