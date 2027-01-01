package store

// OwnerWalksIssueTree preserves full-path cycle, depth, status and inheritance checks through hidden issues.
const OwnerWalksIssueTree OwnerRule = "check the whole issue tree"

// OwnerRecordsIssueWrites preserves complete event ancestry and changed edges without returning hidden identities.
const OwnerRecordsIssueWrites OwnerRule = "record an issue write in full"

// OwnerDerivesIssueEvents appends required bookkeeping on hidden parents and descendants of an authorized write.
const OwnerDerivesIssueEvents OwnerRule = "append the issue events a write derives"

// OwnerRepairsIssueTree restores closed ancestors and their documents and asks when a visible child reopens.
const OwnerRepairsIssueTree OwnerRule = "reopen the closed issues above a child"

// OwnerJudgesSpecForm applies approved definitions across hidden spec ancestors without disclosing them, and tells a
// write that gives a check a CI job whether the check holds a result, whoever may see it.
const OwnerJudgesSpecForm OwnerRule = "judge a document's form by the whole spec and every recorded result"

// OwnerFiltersIssueKeys distinguishes hidden keys from nonexistent keys without returning hidden content.
const OwnerFiltersIssueKeys OwnerRule = "withhold the issue keys a caller cannot see"

// OwnerPlacesIssueRanks preserves global implicit adjacency and tied-rank rewrites; named targets remain caller-authorized.
const OwnerPlacesIssueRanks OwnerRule = "place issue ranks in the global order"

// OwnerComputesAdmittedDeliveryRank preserves the existing decision for one admitted listed project and its existing ranking inputs.
const OwnerComputesAdmittedDeliveryRank OwnerRule = "compute an admitted project's delivery rank"

// OwnerReadsProjectRankOrder orders the issues of one project that the route has admitted by the rank of every issue
// that they block, one hidden from the caller too, as the project's events publish that order. It names no other
// project's issue.
const OwnerReadsProjectRankOrder OwnerRule = "read an admitted project's committed delivery-rank order"

// OwnerReadsIssueInheritance permits scalar inheritance from hidden ancestors of a visible issue without disclosing their identities.
const OwnerReadsIssueInheritance OwnerRule = "read inherited values of a visible issue"

// OwnerCountsIssueRuns counts the stored facts of an issue's runs, those of a hidden item too, and answers the number alone. A page compares
// the number that a route gave it with the one of its live view, so both count the same rows.
const OwnerCountsIssueRuns OwnerRule = "count the stored facts of a visible issue's runs"
