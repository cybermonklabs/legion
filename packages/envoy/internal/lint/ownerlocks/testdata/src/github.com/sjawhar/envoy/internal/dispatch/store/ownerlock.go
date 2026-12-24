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
