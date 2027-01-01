//go:build testhooks || envoy_observation_test

package session

import "github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"

// BeforeMoveHeard, when not nil, is offered each record the session cache's watcher delivers, by
// the session it is keyed by, before the cache applies it. It answers true when it takes the
// record: the cache then leaves the record unapplied, with every reader (Get, List, OnChange) still
// answering the session's earlier entry, until the hook calls apply, once, from a goroutine of its
// own. It answers false to have the cache apply the record at once. It runs on the watcher's
// goroutine and outside the registry's lock, so it must not block: a record it takes waits in the
// hook, and every other session's records apply meanwhile. A record that a whole read of the bucket
// delivers counts as that read's evidence of the session only once it is applied, so a read that
// completes while the hook holds the session's record removes the session's entry. The listener's
// observation build sets it before the registry opens (cmd/listener's relay-before-move-heard
// barrier), so no watcher reads it while it is written.
var BeforeMoveHeard func(sessionID string, apply func()) bool

func aroundMoveHeard(apply func(kvwatch.Entry)) func(kvwatch.Entry) {
	return func(entry kvwatch.Entry) {
		if hold := BeforeMoveHeard; hold != nil && hold(entry.Key, func() { apply(entry) }) {
			return
		}
		apply(entry)
	}
}
