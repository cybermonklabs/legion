package store

// OwnerRefreshesLinkedPullRequests owes a merge-window read and clears the checked mark of each
// pull request an issue write links or unlinks. Hidden repositories and heads must get the same
// refresh as visible ones, without making the issue write fail their policies.
const OwnerRefreshesLinkedPullRequests OwnerRule = "refresh the pull requests an issue link changes"

// OwnerRecordsWithdrawals records the stopped session's withdrawals, including messages its
// stopper cannot read. The session's answer must mark those attempts and append their receipts
// without returning their identities to the stopper.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads resolves and records a persistent head's attribution and its events,
// and records a pull request observed before its head or words have been read. A caller's hidden
// issue must not be erased from the shared head or prevent its replacement, and hidden prior and
// new targets need their attribution events. It also stores what GitHub answered of a commit, which
// a reader who may not read the repository's rows would otherwise make the server ask again, and
// asks the CI reconcile for a whole read of a head that a check is judged at, which may be hidden
// from the check's reader.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"

// OwnerReadsGitHubFactSettings reads only whether the operator selected stored CI answers.
// The control rows remain server-only while ordinary fact content uses the request role.
const OwnerReadsGitHubFactSettings OwnerRule = "read whether stored CI answers are selected"

// OwnerReadsGitHubFactIntegrity returns bounded lane state and check-gap booleans, not CI content.
// Completeness cannot be established from request-filtered server repair records.
const OwnerReadsGitHubFactIntegrity OwnerRule = "read complete integrity metadata for stored GitHub checks"
