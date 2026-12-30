package store

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerRefreshesLinkedPullRequests has a changed link of an issue read its pull request again where the caller may not see
// the repository or the issue the pull request counts for.
const OwnerRefreshesLinkedPullRequests OwnerRule = "refresh the pull requests an issue link changes"

// OwnerStoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets, and the
// corrections of finalized merges that a newly read default branch of their repository owes.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"

// OwnerAnswersReceivedMessage reads and writes one message's delivery for the session that a delivery of it reached
// or is on its way to. Dispatch delivers a message to a session whose person may not read it, as where others have used
// that session too, and its sender still waits for the answer. The route admits only a credential that proves
// that session, and answers it nothing of the message but the words it was sent. An address alone admits nobody.
const OwnerAnswersReceivedMessage OwnerRule = "answer a message that the caller's session received"
