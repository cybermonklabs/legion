package store

// OwnerAttributesPullRequests only reads: it attributes a pull request over every link and issue, those hidden from the
// caller too, and an answer built on it discloses none of the hidden ones.
const OwnerAttributesPullRequests OwnerRule = "attribute pull requests independently of the caller"

// OwnerRefreshesLinkedPullRequests preserves merge-window refreshes for hidden repositories changed by an issue write.
const OwnerRefreshesLinkedPullRequests OwnerRule = "refresh the pull requests an issue link changes"

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"
