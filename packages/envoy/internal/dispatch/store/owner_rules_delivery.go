package store

// OwnerRefreshesLinkedPullRequests preserves merge-window refreshes for hidden repositories changed by an issue write.
const OwnerRefreshesLinkedPullRequests OwnerRule = "refresh the pull requests an issue link changes"

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets, and records a
// pull request observed before its head or words have been read.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"

// OwnerReadsGitHubFactSettings reads only whether the operator selected stored CI answers.
// The control rows remain server-only while ordinary fact content uses the request role.
const OwnerReadsGitHubFactSettings OwnerRule = "read whether stored CI answers are selected"

// OwnerReadsGitHubFactIntegrity returns bounded lane state and check-gap booleans, not CI content.
// Completeness cannot be established from request-filtered server repair records.
const OwnerReadsGitHubFactIntegrity OwnerRule = "read complete integrity metadata for stored GitHub checks"

// OwnerReadsMergeBatches reads the batches and the queue reads of the merge bot. One such row lists many pull requests,
// and one pull request stands in thousands of rows, so the rows store no keys and no request may read them. The read
// gives the caller the rows whose every pull request it may read (PullRequestSight), and no trace of another row.
const OwnerReadsMergeBatches OwnerRule = "read the merge batches whose every pull request the caller may read"
