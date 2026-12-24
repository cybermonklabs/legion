// Package events appends events: the write phase's owner-row lock is the store's (QueueOwnerRow),
// so no function here is an owner-row lock site.
package events

// lockEventOwner locks the event's owner row, which OwnerRowLockSites does not allow here.
func lockEventOwner(queue func(string, ...any)) {
	queue(`select 1 from issues where key = $1 for no key update`) // want `^ownerlocks: the statement in lockEventOwner takes a row lock on`
}

// readOwner is not one of the sites.
func readOwner(queue func(string, ...any)) {
	queue(`select 1 from projects where key = $1 for share`) // want `^ownerlocks: the statement in readOwner takes a row lock on`
}
