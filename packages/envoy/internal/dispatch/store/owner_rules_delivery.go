package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerAttributesPullRequests is ownerrule.AttributesPullRequests, for code that holds the store.
const OwnerAttributesPullRequests = ownerrule.AttributesPullRequests

// OwnerRefreshesLinkedPullRequests preserves merge-window refreshes for hidden repositories changed by an issue write.
const OwnerRefreshesLinkedPullRequests ownerrule.Rule = "refresh the pull requests an issue link changes"

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals ownerrule.Rule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads is ownerrule.StoresPullRequestHeads, for code that holds the store.
const OwnerStoresPullRequestHeads = ownerrule.StoresPullRequestHeads

// OwnerAnswersReceivedMessage reads and writes one message's delivery for the session that a delivery of it reached
// or is on its way to. Dispatch delivers a message to a session whose person may not read it, as where others have used
// that session too, and its sender still waits for the answer. The route admits only a credential that proves
// that session, and answers it nothing of the message but the words it was sent. An address alone admits nobody.
const OwnerAnswersReceivedMessage ownerrule.Rule = "answer a message that the caller's session received"
