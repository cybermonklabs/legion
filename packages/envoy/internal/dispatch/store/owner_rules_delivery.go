package store

// OwnerRefreshesLinkedPullRequests preserves merge-window refreshes for hidden repositories changed by an issue write.
const OwnerRefreshesLinkedPullRequests OwnerRule = "refresh the pull requests an issue link changes"

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"

// OwnerAttributesTaskPulls credits the pull request that a selected plan binds to the plan's issue, and announces the
// issues that its merge delivers to every issue that waits for them, one hidden from the caller too. It answers none of
// those issues.
const OwnerAttributesTaskPulls OwnerRule = "credit a selected plan's pull request and announce its merge"
