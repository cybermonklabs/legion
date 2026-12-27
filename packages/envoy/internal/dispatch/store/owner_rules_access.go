package store

// OwnerCreatesProject writes a new project, its delivery-rank setting and its event.
// The request's viewer was resolved before the project existed and cannot pass its policies.
const OwnerCreatesProject OwnerRule = "create a project before its viewer sees it"

// OwnerManagesProjectAccess reads the owner for the route's authorization check and reads or
// changes authorized access records. An administrator may manage a private project without seeing its content.
const OwnerManagesProjectAccess OwnerRule = "manage a project's access as its owner or administrator"

// OwnerReadsSearchCandidates ranks the BM25 candidates of a search. pg_textsearch scores a text only for a role that
// may read the column its index covers, and no request may read search_items. Each candidate comes from a function that
// applies the caller's policy, and the statement answers no score and no weight of a word.
const OwnerReadsSearchCandidates OwnerRule = "rank the keyword candidates that a search's caller may read"

// OwnerAnswersProjectMembership reads the membership answer for a verified access account.
// The broker must learn whether a person sees a private project that the account itself cannot see.
const OwnerAnswersProjectMembership OwnerRule = "answer a private project's membership for the broker"

// OwnerReadsProjectRepositories reads a project's existence and repositories for a verified
// repository reader. The broker needs every repository of a private project that the reader's own
// credential cannot see.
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

// OwnerReadsCoveredRepositories lists the repository names of every stored pull request head and
// project default for a caller that proves a service alone. The CI intake must keep the evidence of
// repositories that only private projects use, which such a caller does not see.
const OwnerReadsCoveredRepositories OwnerRule = "list every covered repository for a verified service"

// OwnerRecordsConfiguredDeploy compares and records a deploy, and appends its event on each project
// that uses the repository, for the configured recorder of that repository and program alone. A
// recorder sees neither a private project nor the deploys of a repository that only such projects use.
const OwnerRecordsConfiguredDeploy OwnerRule = "record a deploy of the configured recorder's repository and program"

// OwnerAppendsDeployWritten appends the event of a deploy that was just recorded on each project
// that uses its repository. The writer may not see one of them, and that project's readers must
// learn of the deploy all the same. The writer's answer names none of these projects.
const OwnerAppendsDeployWritten OwnerRule = "append a recorded deploy's event on each project that uses its repository"

// OwnerFillsCopiedSources writes the keys of a row that a Going run copies words from, and of the rows that it takes
// them from, before the key fill has reached them. A copy kept without them would stay readable after the project of
// its source became private.
const OwnerFillsCopiedSources OwnerRule = "give the sources of a run's copies their keys"
