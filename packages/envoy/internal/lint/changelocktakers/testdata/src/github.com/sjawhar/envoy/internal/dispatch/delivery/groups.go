package delivery

import "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"

// writeSessionGroup writes a session group under the change log's lock.
func writeSessionGroup(batch *Batch) { // allowed: a taker the census names
	queueLockChanges(batch)
	queueLockChanges(batch)
}

// groups writes and deletes session groups.
type groups struct{}

// DeleteSessionGroup deletes a session group under the change log's lock.
func (groups) DeleteSessionGroup(batch *Batch) { // allowed: a method the census names by its own name
	queueLockChanges(batch)
}

// plantedLockTaker is the plan's plant: a taker the census does not name.
func plantedLockTaker(batch *Batch) { queueLockChanges(batch) } // want `^changelocktakers: groups\.go:plantedLockTaker -> queueLockChanges takes the change log's lock and changeLockGoTakers does not name it: add it with the test that drives the lock it takes, so the lock order tests cover each taker$`

// literalTaker takes the lock in a function literal of its body.
func literalTaker(batch *Batch) func() { // want `^changelocktakers: groups\.go:literalTaker -> queueLockChanges takes the change log's lock`
	return func() { queueLockChanges(batch) }
}

// bothTaker names the queue and the registry's take both, each a taker of its own: the census
// names the first alone.
func bothTaker(batch *Batch) { // want `^changelocktakers: groups\.go:bothTaker -> LockDeliveryChangeLog takes the change log's lock`
	queueLockChanges(batch)
	batch.statements = append(batch.statements, advisorystore.LockDeliveryChangeLog().SQL())
}

// valueTaker hands the queue on as a value.
func valueTaker() func(*Batch) { // want `^changelocktakers: groups\.go:valueTaker -> queueLockChanges takes`
	return queueLockChanges
}

// commentTaker names queueLockChanges only in a comment.
func commentTaker() int { // allowed: a comment names no taker
	return 0
}
