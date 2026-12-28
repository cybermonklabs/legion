**Outcome:** Dispatch loses no comment while it serves beside release 1 or after a rollback: a session gets its own copy of a comment also where release 1 owes it a mention. And a Retry of a mention is no longer dropped as a repeat.

**Why:** INFRA-9372. #11323 keeps private posts private, but it ends a session's copy where release 1 owes that session a mention. If that mention then fails, the session never sees the comment. On `main`, every attempt of a mention also has one key, so Envoy drops a Retry as a repeat once an earlier send was stored.

**Change:**

- **A Retry of a mention goes out as a send of its own.** It opens a new attempt, in the chosen mode, with the attempt's number in its key. A resend of one attempt keeps its key. A Retry of a message keeps its rule.
- **A copy no longer counts an attempt that only the later release sends.** A session's copy, a role's keep and a copy held back go out as if that attempt were not there. The session can then be shown the comment twice.
- **A copy waits only for a mention that is sent before it.** It does not wait for an attempt that a later one has overtaken, nor for a mention that goes out with a later edit.
- **An overtaken attempt holds back nothing.** Once a Retry is delivered, the attempt it overtook delays no later post of the same owner.
- **An attempt that release 1 takes while a batch runs fails nothing.** The post's event waits and is read again. Before, it was backed off, an error was logged and a publish failure counted.
- **A message meant only for a running session is not sent after its first day,** as on `main`.

**Proven by:** the tests under Verification, at the commits named there.

**Not proven:** production. The check `c-guard-deployed` of #11323 follows its deploy, and this change follows that one.

## Contract change census

- **The idempotency key of a comment's mention**: `<comment>:<target>:<mode>` for attempt 1, with `:<attempt>` after it for each later one.
  - Producer: `model.CommentMentionIdempotencyKey`. The comment write, the Retry, the adoption of an old attempt and the outbox call it. Where an attempt has an intent, the outbox reads that intent's own key, so an attempt that an older build wrote keeps the key it went under.
  - Readers: Envoy's listener and the hosts take the key as opaque text and drop a repeat of it. Neither parses it, so neither needs a change.
- **What a Retry answers**: a mention's Retry always answers a new attempt, also over one that waits. The web app and the command line read the attempt number that the answer holds.
- **Tests this change takes out**, because the rule they held is gone: `TestALaterReleasesRoleMentionDecidesOnlyItsAddresseesCopy`, `TestALaterReleasesRoleLookupAndOwnershipBoundaries` and `TestThePublisherHoldsNoCopyBehindALaterReleasesMentionAttempt` held the copy that is no longer left out. The tests of a resumed Retry gave way to tests of a new attempt: `TestARetryOfAMentionGoesOutInItsOwnMode`, `TestARetryOfAMentionWhoseReceiptWasMissedIsDeliveredAgain`, `TestAResentRoleMentionKeepsTheCreateTimeHolder` and their neighbours.

**Order of the rollout:** #11323 first, on each running Dispatch process and each listener. Then this change.

**While the older build and this one serve together, or after a rollback:** nothing is lost that the older build alone would not lose. Until its last process ends, that build decides by its own rules:

- **A Retry that it answers can still reach nobody.** Envoy drops it as a repeat where an earlier send of the mention was stored, and it reads `duplicate`. A Retry that this build answers goes out, whichever build sends it, since the attempt carries its key.
- **A session can still miss one of two texts,** where an edit added a mention and a Retry of it failed: the older build sends the comment's copy and the edit's under one key.
- **Beside release 1, a session can still miss a comment** whose mention only release 1 owes, if that mention fails.
- **New: a session can get one mention twice.** The older build holds an attempt back behind a later one only where both have the same key, so it can send attempt 1 and this build's Retry. Where a Retry failed with no clear answer, it can also send the session's copy beside it.

This comes from reading both builds' code. No test drives these cases with both builds running.

## Verification

- **New behaviour, each with a break that fails it:**
  - `TestARetryKeepsTheCopyOfTheEditThatAddedTheMention`: an edit adds a role, a Retry reaches it, and the claimant still gets both the comment and the edit.
  - `TestAFormerHoldersCopyDoesNotWaitForARetryThatCannotGetThrough`: the role has moved and the new holder cannot be reached. The former holder's copy goes out. Once the Retry is given up, attempt 1 is sent again and the new holder gets the mention.
  - `TestACommentsCopyDoesNotWaitForTheMentionItsEditAdded`: the claimant gets the comment, then the mention, once each.
  - `TestAnAttemptTheLaterReleaseTakesDuringABatchFailsNoEvent`: release 1 takes a message's attempt after the batch read it. Nothing is sent and no failure is counted; the next batch publishes both events, in order.
  - `TestADeliveredRetryLeavesTheLaterPostsFree` and `TestADeliveredRetryFreesTheFormerHoldersCopy`: an overtaken attempt delays nothing.
- **Two tests of #11323's own rule,** which this change adds:
  - `TestTheReferenceReadsSkipAnOwnerlessComment` now runs in each state that the node store can hold a comment's node in (live, proposed, settled, overtaken, gone), and with the node visible to its author alone. #15117 put that store in front of the reads. Without the condition in `loadCommentNodes`, all six fail; without it in the issue's reference list alone, all six fail too.
  - `TestBlockTextsLeavesOutAnOwnerlessCommentsBlock`: no test failed before when the condition in `BlockTexts` was taken out.
  - Run `20261228T143958Z-58d93df4be6e-d44a`, at `58d93df4`.
- **At `58d93df4`,** this change on #11323's head `881f1810`, on the build cluster. None failed:
  - The whole packages `outbox` (412 tests), `refs` (311), `contracts` (161), `routes` (148), `events` (89), `graphstore` (48), `asof` (41), `sessionanswers` (31), `model` (26) and `deliveryaudit` (8). `TestExcerptStatementPlans` and `TestStatementTimings` skip themselves.
  - 122 named `api` tests of the relay, the Retry and the sweep, 13 of the refusal, 87 of the reference reads, 21 of the issue-key census and the locks, and 49 of the listener.
  - `go vet` over every package of `packages/envoy` with its tests, plain and with the tags `e2e`, `multiprocess` and `twobuild`, and the code rules (run `20261228T144251Z-58d93df4be6e-a794`).
  - The web app and the contracts: `//packages/dispatch:bun_test_web_main_features_conversation`, `:typecheck_app`, `:typecheck_test`, `:typecheck_e2e`, the browser target of `mention-composer.e2e.ts` (`:e2e_full_shard_1075`) and `//packages/contracts:bun_test` (run `20261228T144530Z-58d93df4be6e-5e24`).
  - `//:gazelle_test`, `//packages/envoy/checks/subject-order:subject_order_test`, `//scripts/search-measure:unittest_measure_test`, `//packages/dispatch:stub_recordings_test` and the line breaks of the guides (run `20261228T144259Z-58d93df4be6e-15d2`).
- **The three checks of this change, each with its breaks, at `58d93df4`:**
  - **A Retry goes out:** `TestARetryOfAMentionGoesOutInItsOwnMode` starts Dispatch on a scratch Postgres and a local NATS. @@RETRY@@ (run `20261228T145128Z-58d93df4be6e-d543`).
  - **A direct post passes every listener:** `TestThePrivateRulePassesADirectPostToItsOwnSession`. It fails with the direct-post rule taken out of the private-project check, and with every frame let through that names no project (run `20261228T144252Z-58d93df4be6e-c113`).
  - **No copy is lost:** `TestALaterReleasesAttemptEndsNoSessionsCopy`, `TestALaterReleasesAttemptDecidesNoRoleCopy` and `TestALaterReleasesAttemptLeavesTheMentionsThisBuildSettled`. With #11323's skip put back at any one of its four reads, at least one of them fails, and so it does where the outbox sends the attempt itself (run `20261228T145505Z-58d93df4be6e-eca8`).
- **At `820ff5a6`,** the same rule for a waiting copy, on a trial base with #12926 and #14291: each half of the rule, taken out, failed its own test (run `20261228T094623Z-820ff5a69cee-484a`).

Checks: `dispatch results --issue INFRA-9372` at `@@HEAD@@`.
