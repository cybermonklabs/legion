package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerRefreshesLinkedPullRequests preserves merge-window refreshes for hidden repositories changed by an issue write.
const OwnerRefreshesLinkedPullRequests ownerrule.Rule = "refresh the pull requests an issue link changes"

// OwnerRecordsWithdrawals records every stopped-session withdrawal without disclosing hidden message identities.
const OwnerRecordsWithdrawals ownerrule.Rule = "record every message the stopped session withdrew"

// OwnerStoresPullRequestHeads reads and writes what the server stores of GitHub's pull requests: their heads and
// attribution, the pull requests and branches of a commit, and the commits that hold a merge. Each is stored once for
// every reader, so a row that depended on the caller would change what another caller reads. The server takes the
// repositories, commits and issues that it asks for from records the caller may read, and a caller's answer names no
// other issue that a row is attributed to.
const OwnerStoresPullRequestHeads ownerrule.Rule = "store pull request heads independently of the caller"

// OwnerJudgesPullRequestSights reads which issues hold or link the pull requests and issues of GitHub's that an answer names,
// and the titles and branches stored for them. One issue that the caller may not see hides such a pull request, so a row that
// this read left out would show it. The caller learns whether a pull request is hidden, and not which issue hides it.
const OwnerJudgesPullRequestSights ownerrule.Rule = "decide which pull requests the caller sees"

// OwnerAnswersReceivedMessage reads and writes one message's delivery for the session that a delivery of it reached
// or is on its way to. Dispatch delivers a message to a session whose person may not read it, as where others have used
// that session too, and its sender still waits for the answer. The route admits only a credential that proves
// that session, and answers it nothing of the message but the words it was sent. An address alone admits nobody.
const OwnerAnswersReceivedMessage ownerrule.Rule = "answer a message that the caller's session received"

// OwnerAttributesTaskPulls credits the pull request that a selected plan binds to the plan's issue, and announces the
// issues that its merge delivers to every issue that waits for them, one hidden from the caller too. It answers none of
// those issues.
const OwnerAttributesTaskPulls ownerrule.Rule = "credit a selected plan's pull request and announce its merge"
