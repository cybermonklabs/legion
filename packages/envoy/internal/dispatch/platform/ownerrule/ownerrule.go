// Package ownerrule holds the type of an owner rule alone, so that a route can declare one without reaching the store.
package ownerrule

// Rule identifies a narrow operation whose invariants require rows hidden from its caller.
type Rule string

// WeighsRelatedTerms is store.OwnerWeighsRelatedTerms.
const WeighsRelatedTerms Rule = "weigh the words of a caller's own text by their counts in a project the caller reads"
