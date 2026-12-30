package store

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets, and the
// corrections of finalized merges that a newly read default branch of their repository owes.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"

// OwnerAnswersReceivedMessage reads and writes one message's delivery for the session that a delivery of it reached
// or is on its way to. Dispatch delivers a message to a session whose person may not read it, as where others have used
// that session too, and its sender still waits for the answer. The route admits only a credential that proves
// that session, and answers it nothing of the message but the words it was sent. An address alone admits nobody.
const OwnerAnswersReceivedMessage OwnerRule = "answer a message that the caller's session received"

// OwnerReadsMergeBatches reads the batches and the queue reads of the merge bot. One such row lists many pull requests,
// and one pull request stands in thousands of rows, so the rows store no keys and no request may read them. The read
// gives the caller the rows whose every pull request it may read (PullRequestSight), and no trace of another row.
const OwnerReadsMergeBatches OwnerRule = "read the merge batches whose every pull request the caller may read"

// OwnerReadsMergeReports reads the server-only facts of the merge window that the tail of a merge queue is planned from.
// The route admits the reader and the repository first. The read decides nothing of what is hidden, so the route judges
// each pull request before it answers: a reader from whom the recorded queue lists a hidden pull request is given the
// answer for a queue that was never read.
const OwnerReadsMergeReports OwnerRule = "read the merge window's own records for the tail of its queue"
