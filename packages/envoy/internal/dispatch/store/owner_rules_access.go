package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerCreatesProject writes a new project and its event before the viewer can see it.
const OwnerCreatesProject ownerrule.Rule = "create a project before its viewer sees it"

// OwnerManagesProjectAccess permits authorized management without granting an administrator private content access.
const OwnerManagesProjectAccess ownerrule.Rule = "manage a project's access as its owner or administrator"

// OwnerRecordsReachedProjects records which sessions reached a project when a person loses it. The rules for sessions read
// that record, and no request may write it. The caller gets nothing of it back.
const OwnerRecordsReachedProjects OwnerRule = "record the projects that the sessions of a person who loses one reached"

// OwnerWeighsRelatedTerms counts, in a project that the caller reads, the items that hold each word of the caller's own
// title and text, for the related-item check and the near-copy check. No request may read search_items or the kept word
// counts. Only the words of the caller's text go in, and only their counts and the project's number of items come out.
const OwnerWeighsRelatedTerms ownerrule.Rule = "weigh the words of a caller's own text by their counts in a project the caller reads"

// OwnerReadsNearCopies reads, for the near-copy check of a new issue, the items of the project that the caller creates in
// that hold the words of the caller's own title and text, and the items that the search worker has not taken yet. No
// request may read search_items or search_items_queue. The statement tests each candidate against what the caller sees,
// and only the issues that pass come out.
const OwnerReadsNearCopies ownerrule.Rule = "find the near copies of a caller's own new issue among the issues that the caller sees"

// OwnerAnswersProjectMembership answers membership for a verified broker account that cannot itself see the project.
const OwnerAnswersProjectMembership ownerrule.Rule = "answer a private project's membership for the broker"

// OwnerReadsProjectRepositories answers repositories to a verified repository reader, independently of its credential's project visibility.
const OwnerReadsProjectRepositories ownerrule.Rule = "read a private project's repositories for the broker"

// OwnerReadsRepositoryReferences reads whether any project names a repository, and whether one the
// caller sees does. A repository that only hidden projects name must be told from one no project
// names, and the answer is those two facts, with no project or issue in it. It also reads the name
// that a renamed repository has now, which the caller is judged by and never told.
const OwnerReadsRepositoryReferences OwnerRule = "read whether a hidden project names a repository"

// OwnerManagesProjectPrivacyState reads a project's privacy state and latest preparation, and
// records a configured privacy store's acknowledgement, for a store that does not see the project.
const OwnerManagesProjectPrivacyState ownerrule.Rule = "read and acknowledge a private project's privacy state for a configured store"

// OwnerReadsProjectExclusionRoster reads a project's key, name and explicit member emails for the
// configured read-only broker service alone, without granting the caller access to project content.
const OwnerReadsProjectExclusionRoster ownerrule.Rule = "read a private project's exclusion roster for the configured read-only broker service"

// OwnerCountsOwnRuns reads how many runs the caller has queued and whether one of their runs continues another. A run of
// a project that the person has lost since is hidden from them, and it still takes its place in both.
const OwnerCountsOwnRuns ownerrule.Rule = "count the caller's own queued and continued command-bar runs"

// OwnerReadsGoingLaterWrites reads the latest matching event identity for an authorized reversal.
// Hidden events must preserve later changes without disclosing their bodies or actors.
const OwnerReadsGoingLaterWrites ownerrule.Rule = "detect later writes before reversing an authorized command-bar change"

// OwnerReversesOwnRun reads the effects of the caller's own finished run and keeps the receipt of each one undone. One
// hidden item hides a whole plan, and the caller may still undo the changes that they see, so the route judges each
// effect by its own item before it acts on it or answers it.
const OwnerReversesOwnRun ownerrule.Rule = "undo the visible effects of the caller's own command-bar run"

// OwnerReadsGoingReplayEvidence enumerates the retained inputs of an otherwise admitted run.
// Caller-role item checks need denied identities too, but no identity or payload leaves that decision.
const OwnerReadsGoingReplayEvidence ownerrule.Rule = "enumerate an admitted Going run's retained replay evidence"

// OwnerFillsCopiedSources writes the keys of a row that a Going run copies words from, and of the rows that it takes
// them from, before the key fill has reached them. A copy kept without them would stay readable after the project of
// its source became private.
const OwnerFillsCopiedSources ownerrule.Rule = "give the sources of a run's copies their keys"

// OwnerFindsCopiedProjects reads which of the names that a Going run copies are projects. To the caller a hidden project
// looks like a name that no project has, and the copy would lose its protection.
const OwnerFindsCopiedProjects ownerrule.Rule = "find which names in a run's copies are projects"

// OwnerFiltersTimelinePulls classifies requested pull requests and repositories for timeline signs.
// Hidden issue links and repository associations still count, while their identities stay in the decision.
const OwnerFiltersTimelinePulls ownerrule.Rule = "filter the pull requests for issue timeline signs"

// OwnerFindsTimelineReportEvents finds event IDs for the receipts of visible finished runs.
// The request role reads the dates by those IDs, so event row security still applies.
const OwnerFindsTimelineReportEvents ownerrule.Rule = "find the acceptance events of visible timeline comparison runs"

// OwnerFindsTimelineOutsideWriteEvents finds event IDs by issue and session. The request role
// reads the event values by ID, where the events policy controls what is visible.
const OwnerFindsTimelineOutsideWriteEvents ownerrule.Rule = "find the event IDs of outside writes on a timeline"

// OwnerReadsSearchCoverage reads the counts that the server keeps over every project for the search's coverage report. No
// request may read those counts, and the routes answer the report only to a caller that may read every item they count.
const OwnerReadsSearchCoverage ownerrule.Rule = "read the search coverage counts that the server keeps over every project"
