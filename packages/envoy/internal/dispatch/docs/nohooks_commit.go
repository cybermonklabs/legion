//go:build !testhooks

package docs

import "github.com/reearth/ygo/crdt"

type commitHooks struct{}

type commitNotes struct{}

func (*commitNotes) keep(*roomRendering, *commitNote) {}

func (*commitHooks) classDelivered(string, *roomCursor, uint64, crdt.LoggedUpdate, *commitNote) {}

func (*commitHooks) classQueued(string, *roomCursor, uint64, bool, bool) {}

func (*commitHooks) forkPointPosition(string) {}

func (*commitHooks) coldForkDecoded(string) {}

func (*commitHooks) openRead(string) {}

func (*commitHooks) stepBegins(*liveStep) (ended func()) { return func() {} }

func (*commitHooks) writesInStep(string, *crdt.Transaction) (wrote func()) { return func() {} }

func (*commitHooks) differenceTaken(string, int) {}

func (*commitHooks) readPointDrain(string) {}

func (*commitHooks) residentBuildPublish(string) {}

func (*commitHooks) storedTextCounts(string) {}

func (*commitHooks) writeSchemaCheck() {}

func (*commitHooks) writeStep(*Ledger) {}
