package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerWalksIssueTree preserves full-path cycle, depth, status and inheritance checks through hidden issues.
const OwnerWalksIssueTree ownerrule.Rule = "check the whole issue tree"

// OwnerWalksPlanIssues finds the issues below one that the caller sees, through a hidden one too: an issue that the caller
// sees stands in the plan under its nearest visible ancestor. It answers the visible issues alone.
const OwnerWalksPlanIssues ownerrule.Rule = "walk the issues of a plan through hidden ones"

// OwnerJudgesNodeWrites judges the caller's write of an issue's nodes as the write's own route would, and answers yes or no alone.
const OwnerJudgesNodeWrites ownerrule.Rule = "judge whether the caller may write an issue's nodes"

// OwnerReadsNodeRevisions reads the revisions of nodes and of words that the caller sees, as a later write compares them: the newest
// row of a node can be one that the caller may not see. A revision is a number and names nothing.
const OwnerReadsNodeRevisions ownerrule.Rule = "read the revisions that a later write compares"

// OwnerRecordsIssueWrites preserves complete event ancestry and changed edges without returning hidden identities.
const OwnerRecordsIssueWrites ownerrule.Rule = "record an issue write in full"

// OwnerDerivesIssueEvents appends required bookkeeping on hidden parents and descendants of an authorized write.
const OwnerDerivesIssueEvents ownerrule.Rule = "append the issue events a write derives"

// OwnerRepairsIssueTree restores closed ancestors and their documents and asks when a visible child reopens.
const OwnerRepairsIssueTree ownerrule.Rule = "reopen the closed issues above a child"

// OwnerJudgesSpecForm applies approved definitions across hidden spec ancestors without disclosing them, and tells a
// write that gives a check a CI job whether the check holds a result, whoever may see it.
const OwnerJudgesSpecForm ownerrule.Rule = "judge a document's form by the whole spec and every recorded result"

// OwnerFiltersIssueKeys distinguishes hidden keys from nonexistent keys without returning hidden content.
const OwnerFiltersIssueKeys ownerrule.Rule = "withhold the issue keys a caller cannot see"

// OwnerPlacesIssueRanks preserves global implicit adjacency and tied-rank rewrites; named targets remain caller-authorized.
const OwnerPlacesIssueRanks ownerrule.Rule = "place issue ranks in the global order"

// OwnerComputesAdmittedDeliveryRank preserves the existing decision for one admitted listed project and its existing ranking inputs.
const OwnerComputesAdmittedDeliveryRank ownerrule.Rule = "compute an admitted project's delivery rank"

// OwnerReadsProjectRankOrder orders the issues of one project that the route has admitted by the rank of every issue
// that they block, one hidden from the caller too, as the project's events publish that order. It names no other
// project's issue.
const OwnerReadsProjectRankOrder ownerrule.Rule = "read an admitted project's committed delivery-rank order"

// OwnerFindsMovedRankOrders finds the projects whose delivery-rank order an issue write can move through its blockers,
// a project hidden from the writer too, so that its stored order does not stay old. The writer learns no name of them.
const OwnerFindsMovedRankOrders ownerrule.Rule = "find the projects whose delivery order an issue write moves"

// OwnerReadsIssueInheritance permits scalar inheritance from hidden ancestors of a visible issue without disclosing their identities.
const OwnerReadsIssueInheritance ownerrule.Rule = "read inherited values of a visible issue"

// OwnerCountsIssueRuns counts the stored facts of an issue's runs, those of a hidden item too, and answers the number alone. A page compares
// the number that a route gave it with the one of its live view, so both count the same rows.
const OwnerCountsIssueRuns ownerrule.Rule = "count the stored facts of a visible issue's runs"
