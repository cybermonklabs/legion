package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerWalksIssueTree preserves full-path cycle, depth, status and inheritance checks through hidden issues.
const OwnerWalksIssueTree ownerrule.Rule = "check the whole issue tree"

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

// OwnerReadsPlanHolder reads who holds the planning task of one issue: the attempt, and the issue, project and run of its team. A request asks
// it of the issue that it writes about, and twice of an issue that its caller may not see: a plan that drops a task asks it of each issue that
// waits on the task, to find where the notice goes, and a result asks it of its check's issue, to decide whether to read pull requests at GitHub.
// No answer and no refusal holds what it read there.
const OwnerReadsPlanHolder ownerrule.Rule = "read who holds an issue's planning task"

// OwnerChecksTeamRun reads whether a named run of a team still holds the planning task of the team's own issue, one hidden from the caller too,
// and by which attempt. The run and its project come from a stored attempt, or from a daemon that names a run of its own project.
const OwnerChecksTeamRun ownerrule.Rule = "check that a team's run still holds its plan"

// OwnerPlacesIssueRanks preserves global implicit adjacency and tied-rank rewrites; named targets remain caller-authorized.
const OwnerPlacesIssueRanks ownerrule.Rule = "place issue ranks in the global order"

// OwnerComputesAdmittedDeliveryRank preserves the existing decision for one admitted listed project and its existing ranking inputs.
const OwnerComputesAdmittedDeliveryRank ownerrule.Rule = "compute an admitted project's delivery rank"

// OwnerReadsProjectRankOrder orders the issues of one project that the route has admitted by the rank of every issue
// that they block, one hidden from the caller too, as the project's events publish that order. It names no other
// project's issue.
const OwnerReadsProjectRankOrder ownerrule.Rule = "read an admitted project's committed delivery-rank order"

// OwnerPublishesRankOrders gives each project whose delivery-rank order a write moves its new order, a project that the
// writer does not see too. The order goes into that project's own event, and the writer's answer names no such project.
const OwnerPublishesRankOrders ownerrule.Rule = "publish the delivery-rank orders that a write moves"

// OwnerReadsIssueInheritance permits scalar inheritance from hidden ancestors of a visible issue without disclosing their identities.
const OwnerReadsIssueInheritance ownerrule.Rule = "read inherited values of a visible issue"

// OwnerCountsIssueRuns counts the stored facts of an issue's runs, those of a hidden item too, and answers the number alone. A page compares
// the number that a route gave it with the one of its live view, so both count the same rows.
const OwnerCountsIssueRuns ownerrule.Rule = "count the stored facts of a visible issue's runs"
