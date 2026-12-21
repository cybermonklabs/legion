// Package sessiontiming holds the timings of Envoy session registration, for a caller outside
// this module: the interval at which a pane's pi-envoy plugin refreshes its listener
// registration, how long a session's last registration keeps it live to the listener, and one
// listener call's attempts, per-attempt timeout and retry delay.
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

// Heartbeat is how often a pane refreshes its registration, and LiveWindow how long a session's
// last registration keeps it live to the listener.
// CallTimeout is how long one listener call attempt waits, CallRetryDelay the longest pause before
// the next attempt, which envoy-client draws uniformly from half of it to all of it, and
// CallAttempts how many attempts one call makes. Each is the generated contracts constant itself,
// shared across module boundaries. Only tests of the daemon module read them: the test that holds
// the rule - three refreshes and one whole call strictly inside the live window
// (packages/daemon/internal/daemon/session_timing_test.go), which reads all five - and the idle
// rig's role process, which pauses the whole CallRetryDelay before it makes a registration call
// again (postListener in packages/daemon/internal/daemon/idle_rig_agent_test.go); no production
// code reads them.
const (
	Heartbeat      = contracts.SessionHeartbeat
	LiveWindow     = contracts.SessionLiveWindow
	CallTimeout    = contracts.ListenerCallTimeout
	CallRetryDelay = contracts.ListenerCallRetryDelay
	CallAttempts   = contracts.ListenerCallAttempts
)
