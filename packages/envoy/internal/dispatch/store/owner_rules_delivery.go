package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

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

// OwnerAttributesTaskPulls credits the pull request that a selected plan binds to the plan's issue, and announces the
// issues that its merge delivers to every issue that waits for them, one hidden from the caller too. It answers none of
// those issues.
const OwnerAttributesTaskPulls ownerrule.Rule = "credit a selected plan's pull request and announce its merge"

// OwnerReadsBaseMergeRecords reads the records that the merge of an issue's pull requests rests on. Whoever sees the
// issue gets each of them, and a task, a report or a pull request can belong to a project that they do not see.
const OwnerReadsBaseMergeRecords ownerrule.Rule = "read the records that an issue's merges rest on"
