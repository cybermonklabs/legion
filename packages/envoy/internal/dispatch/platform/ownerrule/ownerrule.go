// Package ownerrule holds the type of an owner rule, and the rules that an operation of package dispatchops declares,
// so that a route can declare one without reaching the store.
package ownerrule

// Rule identifies a narrow operation whose invariants require rows hidden from its caller.
type Rule string

// AttributesPullRequests only reads: it attributes a pull request over every link and issue, and finds the issues
// that a save locks and tells of its merge, those hidden from the caller too. An answer built on it discloses none of
// the hidden ones.
const AttributesPullRequests Rule = "attribute pull requests independently of the caller"

// StoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets.
const StoresPullRequestHeads Rule = "store pull request heads independently of the caller"

// JudgesChecks reads every result of a visible issue's checks, those that hidden issues recorded included, so
// that the state of a check is one for all. Whether a result recorded without a CI run counts depends on the step that
// recorded it, so the rule also reads the plan, the steps and the role holders of the issue that holds the result. No
// result, issue, writer or role that the caller may not see is returned.
const JudgesChecks Rule = "judge a check by every result recorded for it"
