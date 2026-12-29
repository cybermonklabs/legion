package store

// OwnerWalksIssueTree preserves full-path cycle, depth, status and inheritance checks through hidden issues.
const OwnerWalksIssueTree OwnerRule = "check the whole issue tree"

// OwnerRecordsIssueWrites preserves complete event ancestry and changed edges without returning hidden identities.
const OwnerRecordsIssueWrites OwnerRule = "record an issue write in full"

// OwnerDerivesIssueEvents appends required bookkeeping on hidden parents and descendants of an authorized write.
const OwnerDerivesIssueEvents OwnerRule = "append the issue events a write derives"

// OwnerRepairsIssueTree restores closed ancestors and their documents and asks when a visible child reopens.
const OwnerRepairsIssueTree OwnerRule = "reopen the closed issues above a child"

// OwnerJudgesSpecForm applies approved definitions across hidden spec ancestors without disclosing them.
const OwnerJudgesSpecForm OwnerRule = "judge the whole spec's approved definitions"

// OwnerFiltersIssueKeys distinguishes hidden keys from nonexistent keys without returning hidden content.
const OwnerFiltersIssueKeys OwnerRule = "withhold the issue keys a caller cannot see"

// OwnerPlacesIssueRanks preserves global implicit adjacency and tied-rank rewrites; named targets remain caller-authorized.
const OwnerPlacesIssueRanks OwnerRule = "place issue ranks in the global order"

// OwnerComputesAdmittedDeliveryRank preserves the existing decision for one admitted listed project and its existing ranking inputs.
const OwnerComputesAdmittedDeliveryRank OwnerRule = "compute an admitted project's delivery rank"

// OwnerReadsProjectOrderInputs reads the issues of a project and of every public project for its
// stored order, without returning protected inputs to the caller.
const OwnerReadsProjectOrderInputs OwnerRule = "read the inputs of a project's stored order"

// OwnerRecordsProjectOrder locks and advances the revision of an order that an admitted write
// moves, and appends its matching project.updated event on that project's own lane.
const OwnerRecordsProjectOrder OwnerRule = "record a project's moved stored order"

// OwnerReadsIssueInheritance permits scalar inheritance from hidden ancestors of a visible issue without disclosing their identities.
const OwnerReadsIssueInheritance OwnerRule = "read inherited values of a visible issue"
