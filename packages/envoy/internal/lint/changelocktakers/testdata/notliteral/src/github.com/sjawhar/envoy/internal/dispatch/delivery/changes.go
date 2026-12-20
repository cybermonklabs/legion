// Package delivery builds its census of the lock's takers with a call.
package delivery

// lockChangesStatement takes the change log's lock.
const lockChangesStatement = `select pg_advisory_xact_lock(6900, 0)`

// queueLockChanges queues the change log's lock.
func queueLockChanges(statements []string) []string { // allowed: a census the rule cannot read leaves the takers unread
	return append(statements, lockChangesStatement)
}
