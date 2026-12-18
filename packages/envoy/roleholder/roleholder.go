// Package roleholder names the reasons the Envoy listener gives when it refuses a role publish
// because no live session holds the role, and the times a kept role copy waits by. The listener
// answers such a publish 404 with one of the reasons in the body's `reason`. The Legion daemon's
// notice publisher takes a 404 naming one as "no holder" (packages/daemon/internal/notify), which
// its notice core reads as a refusal. Both modules read this one list so they cannot drift apart: a
// reason the listener gives that the daemon does not know reads as a broken publish path.
//
// A state the listener refuses a role publish for, because no live session holds the role, is
// listed here before the listener gives it.
//
// KeptRoleWindow, KeptCopyExpiryLag and MaxRoleKeeps are in this public package, not in
// internal/bus, because the depguard rule dispatch-reaches-envoy-through-public-packages
// (.golangci-boundaries.yml at the module root) keeps Dispatch out of internal/bus, and the Legion
// daemon's notice core reads the first two as its keep and its lag.
package roleholder

import "time"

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

// KeptRoleWindow bounds forwarding a kept role copy by default and retries of a refused
// role-marked send. Dispatch can ask the listener to use a different keep window for a copy, up
// to bus.KeptRoleWindowMax.
const KeptRoleWindow = time.Hour

// KeptCopyExpiryLag is the most a kept copy's drop, and its dead letter, may come after its keep
// window ends before the listener's sweep names the role at WARN (cmd/listener's
// keptCopySweepWarnAge): an hour, twelve sweep passes. The listener sets no hard bound past it. The
// Legion daemon's notice core waits this long past the keep for a dead letter before it moves a
// notice on by its own bound (packages/daemon/internal/core/notice, Limits.Lag), so the sweep's
// WARN is the production signal that a copy outlived that bound.
const KeptCopyExpiryLag = time.Hour

// MaxRoleKeeps is the most times Dispatch can keep a copy for one role, including its first keep.
const MaxRoleKeeps = 3
