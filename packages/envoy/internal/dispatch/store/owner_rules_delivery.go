package store

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets, and the
// corrections of finalized merges that a newly read default branch of their repository owes.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"
