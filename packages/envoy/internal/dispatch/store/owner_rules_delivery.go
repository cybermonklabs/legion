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

// OwnerAnswersReceivedMessage reads and writes one message's delivery for the session that the message was
// sent to. Dispatch delivers a message to a session whose person may not read it, as where others have used
// that session too, and its sender still waits for the answer. The route admits only a credential that proves
// that session, and answers it nothing of the message but the words it was sent.
const OwnerAnswersReceivedMessage OwnerRule = "answer a message that the caller's session received"

// OwnerReadsMergeBatches reads the batches and the queue reads of the merge bot. One such row lists many pull requests,
// and one pull request stands in thousands of rows, so the rows store no keys and no request may read them. The read
// gives the caller the rows whose every pull request it may read (PullRequestSight), and no trace of another row.
const OwnerReadsMergeBatches OwnerRule = "read the merge batches whose every pull request the caller may read"
