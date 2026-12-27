package store

// OwnerCreatesProject writes a new project, its delivery-rank setting and its event before the viewer can see it.
const OwnerCreatesProject OwnerRule = "create a project before its viewer sees it"

// OwnerManagesProjectAccess permits authorized management without granting an administrator private content access.
const OwnerManagesProjectAccess OwnerRule = "manage a project's access as its owner or administrator"

// OwnerAnswersProjectMembership answers membership for a verified broker account that cannot itself see the project.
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

// OwnerReadsGoingReplayEvidence enumerates the retained inputs of an otherwise admitted run.
// Caller-role item checks need denied identities too, but no identity or payload leaves that decision.
const OwnerReadsGoingReplayEvidence OwnerRule = "enumerate an admitted Going run's retained replay evidence"
