// Package topicmatch publishes how the listener and its bus match a topic against a pattern
// (internal/routing, internal/bus), for code outside Envoy's tree that must match as they do, such
// as Dispatch's tests that compare its recipients with the listener's. It forwards to those
// packages, which stay the one place each rule is described and changed.
package topicmatch

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/routing"
)

// Match reports whether topic matches pattern, whose tokens may be `*` (one token) or a last `>`
// (one or more).
func Match(pattern string, topic string) bool {
	return routing.Match(pattern, topic)
}

// SubjectContains reports whether a filter or subscription on pattern takes every message on
// subject, in the bus's subject grammar.
func SubjectContains(pattern, subject string) bool {
	return bus.SubjectContains(pattern, subject)
}
