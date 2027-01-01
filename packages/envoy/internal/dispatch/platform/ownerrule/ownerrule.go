// Package ownerrule holds the type of an owner rule alone, so that a route can declare one without reaching the store.
package ownerrule

// Rule identifies a narrow operation whose invariants require rows hidden from its caller.
type Rule string
