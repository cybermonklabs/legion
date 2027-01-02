package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerAttributesPullRequests only reads: it attributes a pull request over every link and issue, and finds the issues
// that a save locks and tells of its merge, those hidden from the caller too. An answer built on it discloses none of
// the hidden ones.
const OwnerAttributesPullRequests ownerrule.Rule = "attribute pull requests independently of the caller"

// OwnerRefreshesLinkedPullRequests preserves merge-window refreshes for hidden repositories changed by an issue write.
const OwnerRefreshesLinkedPullRequests ownerrule.Rule = "refresh the pull requests an issue link changes"

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals ownerrule.Rule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads preserves attribution and events across hidden prior and new issue targets.
const OwnerStoresPullRequestHeads ownerrule.Rule = "store pull request heads independently of the caller"

// OwnerAnswersReceivedMessage reads and writes one message's delivery for the session that a delivery of it reached
// or is on its way to. Dispatch delivers a message to a session whose person may not read it, as where others have used
// that session too, and its sender still waits for the answer. The route admits only a credential that proves
// that session, and answers it nothing of the message but the words it was sent. An address alone admits nobody.
const OwnerAnswersReceivedMessage ownerrule.Rule = "answer a message that the caller's session received"

// OwnerOwesCheckStates asks the server to compute the check states of the issue that a task write changed. The write has
// admitted that issue, and the operation stores its key alone and answers nothing.
const OwnerOwesCheckStates ownerrule.Rule = "owe the check states of the issue a task write changes"
