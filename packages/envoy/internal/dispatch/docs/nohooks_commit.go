//go:build !testhooks

package docs

import "github.com/reearth/ygo/crdt"

// commitHooks is empty: production keeps no room commit, delivery, queue or read callbacks.
// The testhooks build's twin holds the hooks a test installs.
type commitHooks struct{}

// commitNotes is empty: production records no test's commit-note JSON.
type commitNotes struct{}

func (*roomRendering) noted(*commitNote) {}

func (*commitHooks) classDelivered(string, *roomCursor, uint64, crdt.LoggedUpdate, *commitNote) {}

func (*commitHooks) classQueued(string, *roomCursor, uint64, bool, bool) {}

func (*commitHooks) forkPointPosition(string) {}

func (*commitHooks) readPointDrain(string) {}

func (*commitHooks) residentBuildPublish(string) {}

func (*commitHooks) storedTextCounts(string) {}
