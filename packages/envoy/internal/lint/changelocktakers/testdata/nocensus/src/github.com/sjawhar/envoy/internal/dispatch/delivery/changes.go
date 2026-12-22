// Package delivery has lost the census of its lock's takers.
package delivery // want `^changelocktakers: no test file of package delivery declares changeLockGoTakers with a value, so nothing holds the functions that take the change log's lock to the lock order tests$`

// lockChangesStatement takes the change log's lock.
const lockChangesStatement = `select pg_advisory_xact_lock(6900, 0)`

// queueLockChanges queues the change log's lock.
func queueLockChanges(statements []string) []string { // allowed: no census, so the rule reads no taker
	return append(statements, lockChangesStatement)
}
