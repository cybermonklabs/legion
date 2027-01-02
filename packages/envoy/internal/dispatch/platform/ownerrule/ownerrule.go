// Package ownerrule holds the type of an owner rule and the rules that an operation declares, so that a route
// can declare one without reaching the store.
package ownerrule

// Rule identifies a narrow operation whose invariants require rows hidden from its caller.
type Rule string

// JudgesChecks reads every result of a visible issue's checks, those that hidden issues recorded included, so
// that the state of a check is one for all. Whether a result recorded without a CI run counts depends on the step that
// recorded it, so the rule also reads the plan, the steps and the role holders of the issue that holds the result. No
// result, issue, writer or role that the caller may not see is returned.
const JudgesChecks Rule = "judge a check by every result recorded for it"

// AttributesPullRequests only reads: it attributes a pull request over every link and issue, and finds the issues
// that a save locks and tells of its merge, those hidden from the caller too. An answer built on it discloses none of
// the hidden ones.
const AttributesPullRequests Rule = "attribute pull requests independently of the caller"

// DerivesIssueEvents appends required bookkeeping on hidden parents and descendants of an authorized write.
const DerivesIssueEvents Rule = "append the issue events a write derives"

// FiltersIssueKeys distinguishes hidden keys from nonexistent keys without returning hidden content.
const FiltersIssueKeys Rule = "withhold the issue keys a caller cannot see"

// FindsMovedRankOrders finds the projects whose delivery-rank order an issue write can move through its blockers,
// a project hidden from the writer too, so that its stored order does not stay old. The writer learns no name of them.
const FindsMovedRankOrders Rule = "find the projects whose delivery order an issue write moves"

// JudgesSpecForm applies approved definitions across hidden spec ancestors without disclosing them, and tells a
// write that gives a check a CI job whether the check holds a result, whoever may see it.
const JudgesSpecForm Rule = "judge a document's form by the whole spec and every recorded result"

// PlacesIssueRanks preserves global implicit adjacency and tied-rank rewrites; named targets remain caller-authorized.
const PlacesIssueRanks Rule = "place issue ranks in the global order"

// RecordsIssueWrites preserves complete event ancestry and changed edges without returning hidden identities.
const RecordsIssueWrites Rule = "record an issue write in full"

// RefreshesLinkedPullRequests preserves merge-window refreshes for hidden repositories changed by an issue write.
const RefreshesLinkedPullRequests Rule = "refresh the pull requests an issue link changes"

// RepairsIssueTree restores closed ancestors and their documents and asks when a visible child reopens.
const RepairsIssueTree Rule = "reopen the closed issues above a child"

// StatesDerivedGraph preserves text-derived links and party facts whose hidden ends must not refuse the write.
// A link that only says who wrote, answered, decided, kept or removed an item, or whose agent it is, is such a party fact:
// whoever reads the item or the agent reads the person there.
const StatesDerivedGraph Rule = "state text-derived links and party facts"

// StoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets.
const StoresPullRequestHeads Rule = "store pull request heads independently of the caller"

// WalksIssueTree preserves full-path cycle, depth, status and inheritance checks through hidden issues.
const WalksIssueTree Rule = "check the whole issue tree"

// WritesTextReferences preserves text-derived references when their targets are hidden from the writer.
// A short id that a text writes is resolved among the items of every project, whoever wrote it, so that the reference
// names its item for those who may read it. The writer is answered a hidden item's short id as one that nobody has.
const WritesTextReferences Rule = "derive references from a write's text"
