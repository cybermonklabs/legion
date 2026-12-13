//go:build testhooks

package graphcensus

import "context"

// censusHooks are where a test steps into a census (storeCensus). StoreCensus passes none, a nil
// hook runs nothing, and each runs on the census's own context, where its error ends the census.
// The production build's censusHooks is struct{}, and its methods run nothing.
type censusHooks struct {
	// afterHistoryLookup runs once the census has looked up which relation holds the block
	// history and before it opens its transaction (openCensusSnapshot): where a test drops that
	// relation, as the migration that drops document_block_texts would between the two.
	afterHistoryLookup func(ctx context.Context) error
	// afterCensusSnapshot runs once the census has looked up the store (storeAbsence), whose
	// first select takes the census's snapshot, and before it reads anything else: where a test
	// commits a write, or starts a migration, that the census's later reads must not see.
	afterCensusSnapshot func(ctx context.Context) error
	// afterKind runs once each kind has been read and before anything after it is: how a test
	// commits a write between two of the census's reads and asks whether the reads after it
	// still answer the snapshot the first one took.
	afterKind func(ctx context.Context, kind string) error
	// lockOff leaves the block history unlocked, the control of the test that holds a census
	// and the drop of document_block_texts to one order.
	lockOff bool
}

// historyLooked runs afterHistoryLookup, where a test set one.
func (h censusHooks) historyLooked(ctx context.Context) error {
	if h.afterHistoryLookup == nil {
		return nil
	}
	return h.afterHistoryLookup(ctx)
}

// snapshotTaken runs afterCensusSnapshot, where a test set one.
func (h censusHooks) snapshotTaken(ctx context.Context) error {
	if h.afterCensusSnapshot == nil {
		return nil
	}
	return h.afterCensusSnapshot(ctx)
}

// kindRead is the hook censusOfKinds runs after each kind: afterKind, nil where a test set none.
func (h censusHooks) kindRead() func(ctx context.Context, kind string) error { return h.afterKind }

// historyUnlocked reports whether a test asked the census to leave the block history unlocked.
func (h censusHooks) historyUnlocked() bool { return h.lockOff }
