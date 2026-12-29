package store

// OwnerRefreshesLinkedPullRequests preserves merge-window refreshes for hidden repositories changed by an issue write.
const OwnerRefreshesLinkedPullRequests OwnerRule = "refresh the pull requests an issue link changes"

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets, and records a
// pull request observed before its head or words have been read. It also stores what GitHub answered of a commit, which a
// reader who may not read the repository's rows would otherwise make the server ask again, and asks the CI reconcile for
// a whole read of a head that a check is judged at, which may be hidden from the check's reader. A request that stores
// nothing attributes the heads it reads by this rule too, so its answer credits the issue that a stored row would.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"

// OwnerReadsGitHubFactSettings reads only whether the operator selected stored CI answers.
// The control rows remain server-only while ordinary fact content uses the request role.
const OwnerReadsGitHubFactSettings OwnerRule = "read whether stored CI answers are selected"

// OwnerReadsGitHubFactIntegrity returns bounded lane state and check-gap booleans, not CI content.
// Completeness cannot be established from request-filtered server repair records.
const OwnerReadsGitHubFactIntegrity OwnerRule = "read complete integrity metadata for stored GitHub checks"

// OwnerAnswersReceivedMessage reads and writes one message's delivery for the session that a delivery of it reached
// or is on its way to. Dispatch delivers a message to a session whose person may not read it, as where others have used
// that session too, and its sender still waits for the answer. The route admits only a credential that proves
// that session, and answers it nothing of the message but the words it was sent. An address alone admits nobody.
const OwnerAnswersReceivedMessage OwnerRule = "answer a message that the caller's session received"

// OwnerReadsMergeBatches reads the batches and the queue reads of the merge bot. One such row lists many pull requests,
// and one pull request stands in thousands of rows, so the rows store no keys and no request may read them. The read
// gives the caller the rows whose every pull request it may read (PullRequestSight), and no trace of another row.
const OwnerReadsMergeBatches OwnerRule = "read the merge batches whose every pull request the caller may read"

// OwnerReadsMergeReports reads the server-only facts of the merge window that a report of it is made from. It serves two
// reports: the tail of a merge queue, whose reader is given the answer for a queue that was never read where the recorded
// queue lists a pull request hidden from them, and the decision journal, whose recorded passes only a reader who sees
// every project may be given. The route admits the reader and the repository first. The read decides nothing of what is
// hidden, so the route judges each pull request before it answers.
const OwnerReadsMergeReports OwnerRule = "read the merge window's own records for its tail and its decisions"
