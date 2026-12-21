// Package store holds the owner lock's levels, which take the owner's advisory lock alone: a row
// lock in one is under the rule.
package store

const ownerRowsIssues = "select key from issues where key = any($1)"

type ownerLockLevel struct {
	rowLock string
}

var (
	ownerLockExclusive = &ownerLockLevel{rowLock: ownerRowsIssues + " for no key update"}             // want `^ownerlocks: the statement in ownerLockExclusive takes a row lock on`
	ownerLockShared    = &ownerLockLevel{rowLock: ownerRowsIssues + " for share"}                     // want `^ownerlocks: the statement in ownerLockShared takes a row lock on`
	ownerLockTry       = &ownerLockLevel{rowLock: ownerRowsIssues + " for no key update skip locked"} // want `^ownerlocks: the statement in ownerLockTry takes a row lock on`
	ownerLockStale     = &ownerLockLevel{rowLock: ownerRowsIssues + " for key share"}                 // want `^ownerlocks: the statement in ownerLockStale takes a row lock on`
)

// lockOwnerRows runs a level's row lock; a statement of its own would be under the rule.
func lockOwnerRows(query func(string, ...any), level *ownerLockLevel) {
	query(level.rowLock)                  // allowed: no statement the fold reads
	query(ownerRowsIssues + " for share") // want `^ownerlocks: the statement in lockOwnerRows takes a row lock on`
}

// QueueOwnerRow takes the event's owner row at the no-key-update level, which OwnerRowLockSites
// allows.
func QueueOwnerRow(queue func(string, ...any)) {
	queue(`select 1 from issues where key = $1 for no key update`)   // allowed: an owner-row lock site of OwnerRowLockSites
	queue(`select 1 from artifacts where id = $1 for no key update`) // allowed: an owner-row lock site of OwnerRowLockSites
	queue(`select 1 from projects where key = $1 for no key update`) // allowed: an owner-row lock site of OwnerRowLockSites
	queue(`select 1 from projects where key = $1 for update`)        // want `^ownerlocks: the statement in QueueOwnerRow locks a row of`
}
