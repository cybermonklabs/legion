// Package store holds the owner lock's levels, whose row locks OwnerRowLockSites allows.
package store

const ownerRowsIssues = "select key from issues where key = any($1)"

type ownerLockLevel struct {
	rowLock string
}

var (
	ownerLockExclusive = &ownerLockLevel{rowLock: ownerRowsIssues + " for no key update"}             // allowed: an owner-row lock site of OwnerRowLockSites
	ownerLockShared    = &ownerLockLevel{rowLock: ownerRowsIssues + " for share"}                     // allowed: an owner-row lock site of OwnerRowLockSites
	ownerLockTry       = &ownerLockLevel{rowLock: ownerRowsIssues + " for no key update skip locked"} // allowed: an owner-row lock site of OwnerRowLockSites
	ownerLockSharedTry = &ownerLockLevel{rowLock: ownerRowsIssues + " for share skip locked"}         // allowed: an owner-row lock site of OwnerRowLockSites
	ownerLockStale     = &ownerLockLevel{rowLock: ownerRowsIssues + " for key share"}                 // want `^ownerlocks: the statement in ownerLockStale takes a row lock on`
)

// lockOwnerRows runs a level's row lock; a statement of its own would be under the rule.
func lockOwnerRows(query func(string, ...any), level *ownerLockLevel) {
	query(level.rowLock)                  // allowed: no statement the fold reads
	query(ownerRowsIssues + " for share") // want `^ownerlocks: the statement in lockOwnerRows takes a row lock on`
}
