package store

// OwnerAttributesPullRequests only reads: it attributes a pull request over every link and issue, those hidden from the
// caller too, and an answer built on it discloses none of the hidden ones.
const OwnerAttributesPullRequests OwnerRule = "attribute pull requests independently of the caller"

// OwnerRefreshesLinkedPullRequests preserves merge-window refreshes for hidden repositories changed by an issue write.
const OwnerRefreshesLinkedPullRequests OwnerRule = "refresh the pull requests an issue link changes"

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals OwnerRule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets, and records a
// pull request observed before its head or words have been read.
const OwnerStoresPullRequestHeads OwnerRule = "store pull request heads independently of the caller"

// OwnerAnswersReceivedMessage reads and writes one message's delivery for the session that a delivery of it reached
// or is on its way to. Dispatch delivers a message to a session whose person may not read it, as where others have used
// that session too, and its sender still waits for the answer. The route admits only a credential that proves
// that session, and answers it nothing of the message but the words it was sent. An address alone admits nobody.
const OwnerAnswersReceivedMessage OwnerRule = "answer a message that the caller's session received"

// OwnerReadsGitHubFactSettings reads only whether the operator selected stored CI answers.
// The control rows remain server-only while ordinary fact content uses the request role.
const OwnerReadsGitHubFactSettings OwnerRule = "read whether stored CI answers are selected"

// OwnerReadsGitHubFactIntegrity returns bounded lane state and check-gap booleans, not CI content.
// Completeness cannot be established from request-filtered server repair records.
const OwnerReadsGitHubFactIntegrity OwnerRule = "read complete integrity metadata for stored GitHub checks"
