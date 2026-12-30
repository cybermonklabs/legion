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

// OwnerJudgesSpecForm reads every approved definition of a spec, so that which of them count for a document follows the
// document's project and not its reader: a private project's count for that project's documents alone. It also tells a
// write that gives a check a CI job whether the check holds a result, whoever may see it.
const OwnerJudgesSpecForm OwnerRule = "judge a document's form by the whole spec and every recorded result"

// OwnerFiltersIssueKeys distinguishes hidden keys from nonexistent keys without returning hidden content.
const OwnerFiltersIssueKeys OwnerRule = "withhold the issue keys a caller cannot see"

// OwnerPlacesIssueRanks preserves global implicit adjacency and tied-rank rewrites; named targets remain caller-authorized.
const OwnerPlacesIssueRanks OwnerRule = "place issue ranks in the global order"

// OwnerMaintainsRankOrders works out the delivery-rank order of every project that an issue write moves, stores its
// revision and appends its event; the write's answer names no hidden project.
const OwnerMaintainsRankOrders OwnerRule = "maintain the rank order of every project a write moves"

// OwnerReadsRankOrders answers the committed delivery-rank order of a project its caller sees. An issue of a hidden
// project that waits for one of its issues moves that order; the answer names the project's own issues alone.
const OwnerReadsRankOrders OwnerRule = "read the rank order of a visible project"

// OwnerComputesAdmittedDeliveryRank preserves the existing decision for one admitted listed project and its existing ranking inputs.
const OwnerComputesAdmittedDeliveryRank OwnerRule = "compute an admitted project's delivery rank"

// OwnerReadsIssueInheritance permits scalar inheritance from hidden ancestors of a visible issue without disclosing their identities.
const OwnerReadsIssueInheritance OwnerRule = "read inherited values of a visible issue"

// OwnerReadsIssueEligibility decides whether a visible issue waits for a blocker its reader cannot see. The answer
// discloses that such a blocker holds the issue, but neither which nor how many.
const OwnerReadsIssueEligibility OwnerRule = "read whether an unseen blocker holds a visible issue"
