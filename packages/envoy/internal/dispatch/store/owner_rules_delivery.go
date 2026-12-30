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

// OwnerAnswersReceivedMessage reads and writes one message's delivery for the session that a delivery of it reached,
// or is on its way to after a yes to handing it over. Dispatch delivers a message to a session whose person may not read
// it, as where others have used that session too, and its sender still waits for the answer. The route admits only a
// credential that proves that session, and answers it nothing of the message but the words it was sent. An address alone
// admits nobody, and neither does a delivery that waits for a decision or was refused.
const OwnerAnswersReceivedMessage OwnerRule = "answer a message that the caller's session received"

// OwnerAnswersReceivedQuestion reads and writes the side question of one definition, or the delivery of one mention on a
// session's file, for the session that it was sent to. The words were handed to that session, and the row can wait for
// a fact of its writer that never comes, so the request role alone would leave the asker without an answer. The route
// admits only a credential that proves that session, and only after a yes to handing it the words. The read asks for the
// session in its own condition, so another session is answered as for an id that nothing has, and the answer tells
// nothing of the row, its thread or its other deliveries that the session was not sent.
const OwnerAnswersReceivedQuestion OwnerRule = "answer a side question or a mention that the caller's session received"

// OwnerFindsThreadRoot walks from a message that the caller reads to the root of its conversation, also past a message
// that the caller may not see. The write takes the root's target and people, and answers nothing of the messages between.
const OwnerFindsThreadRoot OwnerRule = "find the root of the conversation that a visible message is in"

// OwnerReadsMergeBatches reads the batches and the queue reads of the merge bot. One such row lists many pull requests,
// and one pull request stands in thousands of rows, so the rows store no keys and no request may read them. The read
// gives the caller the rows whose every pull request it may read (PullRequestSight), and no trace of another row.
const OwnerReadsMergeBatches OwnerRule = "read the merge batches whose every pull request the caller may read"
