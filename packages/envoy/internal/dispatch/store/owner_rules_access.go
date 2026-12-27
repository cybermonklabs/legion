package store

// OwnerCreatesProject writes a new project, its delivery-rank setting and its event before the viewer can see it.
const OwnerCreatesProject OwnerRule = "create a project before its viewer sees it"

// OwnerManagesProjectAccess permits authorized management without granting an administrator private content access.
const OwnerManagesProjectAccess OwnerRule = "manage a project's access as its owner or administrator"

<<<<<<< 05a4f6ee
// OwnerAnswersProjectMembership answers membership for a verified broker account that cannot itself see the project.
||||||| d853902591c6066fe414bd7f2036c97f2a665487
// OwnerReadsSearchRecords applies the search records' reader rule to every project.
// A hidden project must still refuse a record whose filters or omitted projects require it.
const OwnerReadsSearchRecords OwnerRule = "judge search records against every project"

// OwnerAnswersProjectMembership reads the membership answer for a verified access account.
// The broker must learn whether a person sees a private project that the account itself cannot see.
=======
// OwnerReadsSearchCandidates ranks the BM25 candidates of a search. pg_textsearch scores a text only for a role that
// may read the column its index covers, and no request may read search_items. Each candidate comes from a function that
// applies the caller's policy, and the statement answers no score and no weight of a word.
const OwnerReadsSearchCandidates OwnerRule = "rank the keyword candidates that a search's caller may read"

// OwnerAnswersProjectMembership reads the membership answer for a verified access account.
// The broker must learn whether a person sees a private project that the account itself cannot see.
>>>>>>> origin/legion/i19-e812
const OwnerAnswersProjectMembership OwnerRule = "answer a private project's membership for the broker"

// OwnerReadsProjectRepositories answers repositories to a verified repository reader, independently of its credential's project visibility.
const OwnerReadsProjectRepositories OwnerRule = "read a private project's repositories for the broker"

// OwnerReadsRepositoryReferences reads whether any project names a repository, and whether one the
// caller sees does. A repository that only hidden projects name must be told from one no project
// names, and the answer is those two facts, with no project or issue in it.
const OwnerReadsRepositoryReferences OwnerRule = "read whether a hidden project names a repository"

// OwnerManagesProjectPrivacyState reads a project's privacy state and latest preparation, and
// records a configured privacy store's acknowledgement, for a store that does not see the project.
const OwnerManagesProjectPrivacyState OwnerRule = "read and acknowledge a private project's privacy state for a configured store"

// OwnerReadsProjectExclusionRoster reads a project's key, name and explicit member emails for the
// configured read-only broker service alone, without granting the caller access to project content.
const OwnerReadsProjectExclusionRoster OwnerRule = "read a private project's exclusion roster for the configured read-only broker service"

// OwnerRecordsGoingRunGrant writes the credential reference of an admitted command-bar run.
// Grant references are server-only and cannot be written through the caller's row policies.
const OwnerRecordsGoingRunGrant OwnerRule = "record an admitted command-bar run's credential reference"

// OwnerReadsGoingRunGrant reads the credential reference of an admitted command-bar run and the
// agent token it names.
// The reference validates its original authority without granting access to stored run content.
const OwnerReadsGoingRunGrant OwnerRule = "validate an admitted command-bar run's credential reference"

// OwnerReadsGoingLaterWrites reads the latest matching event identity for an authorized reversal.
// Hidden events must preserve later changes without disclosing their bodies or actors.
const OwnerReadsGoingLaterWrites OwnerRule = "detect later writes before reversing an authorized command-bar change"

// OwnerReversesOwnRun reads the effects of the caller's own finished run and keeps the receipt of each one undone. One
// hidden item hides a whole plan, and the caller may still undo the changes that they see, so the route judges each
// effect by its own item before it acts on it or answers it.
const OwnerReversesOwnRun OwnerRule = "undo the visible effects of the caller's own command-bar run"

// OwnerReadsGoingReplayEvidence enumerates the retained inputs of an otherwise admitted run.
// Caller-role item checks need denied identities too, but no identity or payload leaves that decision.
const OwnerReadsGoingReplayEvidence OwnerRule = "enumerate an admitted Going run's retained replay evidence"

// OwnerFillsCopiedSources writes the keys of a row that a Going run copies words from, and of the rows that it takes
// them from, before the key fill has reached them. A copy kept without them would stay readable after the project of
// its source became private.
const OwnerFillsCopiedSources OwnerRule = "give the sources of a run's copies their keys"

// OwnerFindsCopiedProjects reads which of the names that a Going run copies are projects. To the caller a hidden project
// looks like a name that no project has, and the copy would lose its protection.
const OwnerFindsCopiedProjects OwnerRule = "find which names in a run's copies are projects"
