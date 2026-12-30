package store

// OwnerWalksIssueTree preserves full-path cycle, depth, status and inheritance checks through hidden issues.
const OwnerWalksIssueTree OwnerRule = "check the whole issue tree"

// OwnerRecordsIssueWrites preserves complete event ancestry and changed edges without returning hidden identities.
const OwnerRecordsIssueWrites OwnerRule = "record an issue write in full"

// OwnersOfIssueEvents names the operations whose declared work includes events of issues that their caller may not see.
var OwnersOfIssueEvents = []OwnerRule{OwnerDerivesIssueEvents, OwnerRepairsIssueTree, OwnerStoresPullRequestHeads}

// OwnerDerivesIssueEvents appends the events that an authorized write owes on issues its caller may not see, such as hidden parents and descendants.
const OwnerDerivesIssueEvents OwnerRule = "append the issue events a write derives"

// OwnerRepairsIssueTree restores closed ancestors and their documents and asks when a visible child reopens.
const OwnerRepairsIssueTree OwnerRule = "reopen the closed issues above a child"

// OwnerJudgesSpecForm applies approved definitions across hidden spec ancestors without disclosing them.
const OwnerJudgesSpecForm OwnerRule = "judge the whole spec's approved definitions"

// OwnerFiltersIssueKeys distinguishes hidden keys from nonexistent keys without returning hidden content.
const OwnerFiltersIssueKeys OwnerRule = "withhold the issue keys a caller cannot see"

// OwnerPlacesIssueRanks preserves global implicit adjacency and tied-rank rewrites; named targets remain caller-authorized.
const OwnerPlacesIssueRanks OwnerRule = "place issue ranks in the global order"

// OwnerMaintainsRankOrders works out the delivery-rank order of every project that an issue write moves, stores its
// revision and appends its event; the write's answer names no hidden project.
const OwnerMaintainsRankOrders OwnerRule = "maintain the rank order of every project a write moves"

// OwnerComputesAdmittedDeliveryRank preserves the existing decision for one admitted listed project and its existing ranking inputs.
const OwnerComputesAdmittedDeliveryRank OwnerRule = "compute an admitted project's delivery rank"

// OwnerReadsProjectRankOrder orders the issues of one project that the route has admitted by the rank of every issue
// that they block, one hidden from the caller too, as the project's events publish that order. It names no other
// project's issue.
const OwnerReadsProjectRankOrder OwnerRule = "read an admitted project's committed delivery-rank order"

// OwnerReadsIssueInheritance permits scalar inheritance from hidden ancestors of a visible issue without disclosing their identities.
const OwnerReadsIssueInheritance OwnerRule = "read inherited values of a visible issue"

// OwnerReadsIssueEligibility decides whether a visible issue waits for a blocker its reader cannot see. The answer
// discloses that such a blocker holds the issue, but neither which nor how many.
const OwnerReadsIssueEligibility OwnerRule = "read whether an unseen blocker holds a visible issue"
