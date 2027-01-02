// Package ownerrule holds the type of an owner rule, and the rules that an operation on Huma declares, so that a route can
// declare one without reaching the store.
package ownerrule

// Rule identifies a narrow operation whose invariants require rows hidden from its caller.
type Rule string

// WeighsRelatedTerms counts, in a project that the caller reads, the items that hold each word of the caller's own
// title and text, for the related-item check and the near-copy check. No request may read search_items or the kept word
// counts. Only the words of the caller's text go in, and only their counts and the project's number of items come out.
const WeighsRelatedTerms Rule = "weigh the words of a caller's own text by their counts in a project the caller reads"
