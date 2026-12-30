package store

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets, and the
// corrections of finalized merges that a newly read default branch of their repository owes.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"

// OwnerAttributesTaskPulls credits the pull request that a selected plan binds to the plan's issue, and announces the
// issues that its merge delivers to every issue that waits for them, one hidden from the caller too. It answers none of
// those issues.
const OwnerAttributesTaskPulls OwnerRule = "credit a selected plan's pull request and announce its merge"
