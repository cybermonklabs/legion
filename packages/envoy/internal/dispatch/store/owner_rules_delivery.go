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
