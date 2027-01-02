package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerWalksIssueTree is ownerrule.WalksIssueTree.
const OwnerWalksIssueTree = ownerrule.WalksIssueTree

// OwnerRecordsIssueWrites is ownerrule.RecordsIssueWrites.
const OwnerRecordsIssueWrites = ownerrule.RecordsIssueWrites

// OwnerDerivesIssueEvents is ownerrule.DerivesIssueEvents.
const OwnerDerivesIssueEvents = ownerrule.DerivesIssueEvents

// OwnerRepairsIssueTree is ownerrule.RepairsIssueTree.
const OwnerRepairsIssueTree = ownerrule.RepairsIssueTree

// OwnerJudgesSpecForm is ownerrule.JudgesSpecForm.
const OwnerJudgesSpecForm = ownerrule.JudgesSpecForm

// OwnerFiltersIssueKeys is ownerrule.FiltersIssueKeys.
const OwnerFiltersIssueKeys = ownerrule.FiltersIssueKeys

// OwnerPlacesIssueRanks is ownerrule.PlacesIssueRanks.
const OwnerPlacesIssueRanks = ownerrule.PlacesIssueRanks

// OwnerComputesAdmittedDeliveryRank preserves the existing decision for one admitted listed project and its existing ranking inputs.
const OwnerComputesAdmittedDeliveryRank ownerrule.Rule = "compute an admitted project's delivery rank"

// OwnerReadsProjectRankOrder orders the issues of one project that the route has admitted by the rank of every issue
// that they block, one hidden from the caller too, as the project's events publish that order. It names no other
// project's issue.
const OwnerReadsProjectRankOrder ownerrule.Rule = "read an admitted project's committed delivery-rank order"

// OwnerFindsMovedRankOrders is ownerrule.FindsMovedRankOrders.
const OwnerFindsMovedRankOrders = ownerrule.FindsMovedRankOrders

// OwnerReadsIssueInheritance permits scalar inheritance from hidden ancestors of a visible issue without disclosing their identities.
const OwnerReadsIssueInheritance ownerrule.Rule = "read inherited values of a visible issue"

// OwnerCountsIssueRuns counts the stored facts of an issue's runs, those of a hidden item too, and answers the number alone. A page compares
// the number that a route gave it with the one of its live view, so both count the same rows.
const OwnerCountsIssueRuns ownerrule.Rule = "count the stored facts of a visible issue's runs"
