// Package delivery takes the change log's lock in the functions the census names.
package delivery

// Batch is a batch of statements sent in one round trip.
type Batch struct {
	statements []string
}

// lockChangesStatement takes the change log's lock.
const lockChangesStatement = `select pg_advisory_xact_lock(6900, 0)`

// queueLockChanges queues the change log's lock into batch.
func queueLockChanges(batch *Batch) { // allowed: a taker the census names
	batch.statements = append(batch.statements, lockChangesStatement)
}

// packageTaker is a value outside every function's body, which the rule does not read.
var packageTaker = queueLockChanges // allowed: a name outside a function's body takes no lock in a function
