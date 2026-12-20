// Package events holds the write phase's owner-row lock.
package events

// lockEventOwner takes the event's owner row at the no-key-update level, which OwnerRowLockSites
// allows.
func lockEventOwner(queue func(string, ...any)) {
	queue(`select 1 from issues where key = $1 for no key update`)   // allowed: an owner-row lock site of OwnerRowLockSites
	queue(`select 1 from artifacts where id = $1 for no key update`) // allowed: an owner-row lock site of OwnerRowLockSites
	queue(`select 1 from projects where key = $1 for no key update`) // allowed: an owner-row lock site of OwnerRowLockSites
	queue(`select 1 from projects where key = $1 for update`)        // want `^ownerlocks: the statement in lockEventOwner locks a row of`
}

// readOwner is not one of the sites.
func readOwner(queue func(string, ...any)) {
	queue(`select 1 from projects where key = $1 for share`) // want `^ownerlocks: the statement in readOwner takes a row lock on`
}
