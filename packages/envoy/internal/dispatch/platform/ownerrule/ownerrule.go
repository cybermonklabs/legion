// Package ownerrule holds the type of an owner rule, and the rules that an operation of a module declares, so that a
// route can declare one without reaching the store.
package ownerrule

// Rule identifies a narrow operation whose invariants require rows hidden from its caller.
type Rule string

// JudgesChecks reads every result of a visible issue's checks, those that hidden issues recorded included, so
// that the state of a check is one for all. Whether a result recorded without a CI run counts depends on the step that
// recorded it, so the rule also reads the plan, the steps and the role holders of the issue that holds the result. No
// result, issue, writer or role that the caller may not see is returned.
const JudgesChecks Rule = "judge a check by every result recorded for it"
