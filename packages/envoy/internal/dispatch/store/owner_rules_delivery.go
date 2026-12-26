package store

// OwnerRefreshesLinkedPullRequests owes a merge-window read and clears the checked mark of each
// pull request an issue write links or unlinks. Hidden repositories and heads must get the same
// refresh as visible ones, without making the issue write fail their policies.
const OwnerRefreshesLinkedPullRequests OwnerRule = "refresh the pull requests an issue link changes"

// OwnerRecordsWithdrawals records the stopped session's withdrawals, including messages its
// stopper cannot read. The session's answer must mark those attempts and append their receipts
// without returning their identities to the stopper.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads resolves and records a persistent head's attribution and its events
// against every candidate issue. A caller's hidden issue must not be erased from the shared head
// or prevent its replacement, and hidden prior and new targets need their attribution events.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"

// OwnerAnswersReceivedMessage reads and writes one message's delivery for the session that the message was
// sent to. Dispatch delivers a message to a session whose person may not read it, as where others have used
// that session too, and its sender still waits for the answer. The route admits only a credential that proves
// that session, and answers it nothing of the message but the words it was sent.
const OwnerAnswersReceivedMessage OwnerRule = "answer a message that the caller's session received"
