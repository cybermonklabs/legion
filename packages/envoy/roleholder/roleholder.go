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
// It also holds how long and how often a role with no live holder is waited for (KeptRoleWindow,
// MaxRoleKeeps), which the listener and Dispatch both read, so Dispatch reaches them through a
// package outside the envoy module's internal tree: the listener forwards a kept role copy for
// KeptRoleWindow (cmd/listener, roleKeepWindow), Dispatch retries a refused role-marked send for
// as long (internal/dispatch/api, roleHolderWait), its outbox keeps one event's copy for a role at
// most MaxRoleKeeps times (internal/dispatch/outbox, maxRoleKeeps), and the description of
// Dispatch's ask answer route names both.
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

// KeptRoleWindow bounds forwarding a kept role copy and retries of a refused role-marked send.
const KeptRoleWindow = time.Hour

// MaxRoleKeeps is the most times Dispatch can keep a copy for one role, including its first keep.
const MaxRoleKeeps = 3
