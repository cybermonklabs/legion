//go:build !testhooks

package graphcensus

import "context"

// censusHooks is empty: the production build's census runs no test hook. The testhooks build's
// twin holds the hooks a test steps into a census with.
type censusHooks struct{}

// historyLooked runs nothing: the production build waits for nothing between the census's look-up
// of the block history and its transaction.
func (censusHooks) historyLooked(context.Context) error { return nil }

// snapshotTaken runs nothing: the production build waits for nothing once the census has taken
// its snapshot.
func (censusHooks) snapshotTaken(context.Context) error { return nil }

// kindRead answers nil: the production build runs nothing after each kind.
func (censusHooks) kindRead() func(ctx context.Context, kind string) error { return nil }

// historyUnlocked answers false: the production build always locks the block history it reads.
func (censusHooks) historyUnlocked() bool { return false }
