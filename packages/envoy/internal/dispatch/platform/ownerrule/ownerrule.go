// Package ownerrule holds the type of an owner rule, and the rules that an operation of package dispatchops declares,
// so that a route can declare one without reaching the store.
package ownerrule

// Rule identifies a narrow operation whose invariants require rows hidden from its caller.
type Rule string

// ReadsSearchCoverage reads the counts that the server keeps over every project for the search's coverage report. No
// request may read those counts, and the routes answer the report only to a caller that may read every item they count.
const ReadsSearchCoverage Rule = "read the search coverage counts that the server keeps over every project"
