// Package roleholder names the reasons the Envoy listener gives when it refuses a role publish
// because no live session holds the role. The listener answers such a publish 404 with one of them
// in the body's `reason` and raises one role-lane exception carrying the same `reason`
// (cmd/listener, publishRefusalException). The Legion daemon reads them on both: its notice
// publisher takes a 404 naming one as "no holder yet" and keeps the notice to retry
// (packages/daemon/internal/notify), and its exception consumer re-holds nothing for an exception
// naming one, since that publisher still holds the notice (packages/daemon/internal/daemon,
// notice_exceptions.go). Both modules read this one list so they cannot drift apart: a reason the
// listener gives that the daemon does not know reads as a broken publish path on the first and as
// a malformed exception on the second, which logs an ERROR for every refused publish.
//
// A state the listener refuses a role publish for, because no live session holds the role, is
// listed here before the listener gives it: the listener raises the refusal's exception only for a
// reason IsNoHolderReason accepts.
//
// KeptRoleWindow and MaxRoleKeeps are in this public package, not in internal/bus, because the
// depguard rule dispatch-reaches-envoy-through-public-packages (.golangci-boundaries.yml at the
// module root) keeps Dispatch out of internal/bus. The listener reads KeptRoleWindow only.
package roleholder

import (
	"time"

	"github.com/sjawhar/envoy/internal/session"
)

// Unclaimed is the refusal of a publish to a role no claim names.
const Unclaimed = "unclaimed"

// HolderLapsed is the refusal of a publish to a role whose claim names a session that is no longer
// live, when the listener kept nothing for it: the publish sent keep: false, or the keep failed.
// The listener's 202 that keeps such a publish names the same word as its kept_reason.
const HolderLapsed = "holder_lapsed"

// IsNoHolderReason reports whether reason is one the listener gives when it refuses a role publish
// because no live session holds the role.
func IsNoHolderReason(reason string) bool {
	return reason == Unclaimed || reason == HolderLapsed
}

// HoldsControllerRole reports whether the session state and claim still qualify for
// the controller delivery exception. An unresponsive holder keeps its claim.
func HoldsControllerRole(state string, handedBack bool) bool {
	return !handedBack && (session.State(state) == session.Live || session.State(state) == session.Unresponsive)
}

// KeptRoleWindow bounds forwarding a kept role copy by default and retries of a refused
// role-marked send. Dispatch can ask the listener to use a different keep window for a copy, up
// to bus.KeptRoleWindowMax.
const KeptRoleWindow = time.Hour

// MaxRoleKeeps is the most times Dispatch can keep a copy for one role, including its first keep.
const MaxRoleKeeps = 3
