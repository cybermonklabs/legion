// Package topicmatch publishes how the listener matches a topic against a subscription's pattern
// (internal/routing), for code outside Envoy's tree that must route as the listener does, such as
// Dispatch's tests that compare its recipients with the listener's. It forwards to
// internal/routing, which stays the one place the rule is described and changed.
package topicmatch

import "github.com/sjawhar/envoy/internal/routing"

// Match reports whether topic matches pattern, whose tokens may be `*` (one token) or a last `>`
// (one or more).
func Match(pattern string, topic string) bool {
	return routing.Match(pattern, topic)
}
