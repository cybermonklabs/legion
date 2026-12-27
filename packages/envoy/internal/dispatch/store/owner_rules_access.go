package store

// OwnerCreatesProject writes a new project, its delivery-rank setting and its event before the viewer can see it.
const OwnerCreatesProject OwnerRule = "create a project before its viewer sees it"

// OwnerManagesProjectAccess permits authorized management without granting an administrator private content access.
const OwnerManagesProjectAccess OwnerRule = "manage a project's access as its owner or administrator"

// OwnerReadsSearchRecords judges search-record scope against hidden projects without disclosing their content.
const OwnerReadsSearchRecords OwnerRule = "judge search records against every project"

// OwnerReadsSearchCandidates ranks the keyword candidates of a search. pg_textsearch scores a text only for a role that
// may read the column its index covers, and no request may read search_items. Each candidate comes from a function that
// applies the caller's policy, and the statement answers no score and no weight of a word.
const OwnerReadsSearchCandidates OwnerRule = "rank the keyword candidates that a search's caller may read"

// OwnerAnswersProjectMembership answers membership for a verified broker account that cannot itself see the project.
const OwnerAnswersProjectMembership OwnerRule = "answer a private project's membership for the broker"

// OwnerReadsProjectRepositories answers repositories to a verified repository reader, independently of its credential's project visibility.
const OwnerReadsProjectRepositories OwnerRule = "read a private project's repositories for the broker"

// OwnerManagesProjectPrivacyState permits a configured store to read and acknowledge privacy state without content access.
const OwnerManagesProjectPrivacyState OwnerRule = "read and acknowledge a private project's privacy state for a configured store"

// OwnerReadsProjectExclusionRoster reads explicit member emails for the configured broker service without granting content access.
const OwnerReadsProjectExclusionRoster OwnerRule = "read a private project's exclusion roster for the configured read-only broker service"

// OwnerRecordsGoingRunGrant writes an admitted run's server-only credential reference.
const OwnerRecordsGoingRunGrant OwnerRule = "record an admitted command-bar run's credential reference"
