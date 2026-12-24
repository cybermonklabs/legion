# ApiRegressions: the four api failures at 62dda5fc

Status: DONE_WITH_CONCERNS (see "Concerns"). The four CI tests and the two same-file tests with the same race pass in the pod. Each of the six has a control patch that I ran, and each control fails at the test's own assertion.

Workspace: /legion/workspaces/cybermonklabs/legion/infra-9373. I ran no jj write, git write, Bazel or Gazelle command. I changed **no production file**, and nothing under outbox/. Every go test ran through `slot.sh`, in `./internal/dispatch/api`, as `env GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -count=1 -v -run '<names>' ./internal/dispatch/api`. The probe file `api/zz_apiregressions_probe_test.go` is deleted.

## Summary

None of the four failures is a production defect.

- Test 4, `TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects`, is the real regression. Its test form no longer fits release 1's sight rule, so it fails on every run.
- Tests 1 to 3 are timing races in the tests. Each one fails whenever the relay is slow, and a control that forces the slow interleaving makes each one fail every time.

| Test | Cause | Fix (test files only) |
|---|---|---|
| 4 TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects | The test sends the session's direct replies through `POST /api/v1/messages/{id}/reply` with the shared agent token. Branch commit `9bcfece520` (17:23 UTC on 23 Dec, after ApiFix's passing run at 12:29) changed `sightCommentStatement` for a direct post (`sight.go:507-510`). It used to pass every direct post. Now it applies main's `access.PartyClause` over the post's parties, `[person:alice, session:s1]`. The agent token's viewer is `{"person":null,"session":null,"open":true,"sees":[],"private":true}`. Its SessionClause for s1 is false, because `session_clause_visible` answers false for an open viewer while a project is private and `session_projects_filled` holds no row (`20261121165416_session_clause_filled.up.sql:34`, `when not $3 then false`). So the gate answers 404 MESSAGE_NOT_FOUND. | The session's two direct replies are now written as `comments` rows (`direct_session_id, reply_to, answers, author, body`, selected from the root). Main wrote them as `messages` rows, and release 1 reads comments. A comment says why. The issue replies before VAULT turns private still use the route. |
| 1 TestDirectSendTelemetryMatchesAcceptAndCountsOnlyTheCommit | The server runs on the real clock. If the relay settles more than `relayOutcomeBound` (1 s) after the commit, the bound wins and the Send answers its attempt pending with no envelope. | `clock: clocktest.Held()`: the bound's timer never fires, so the Send answers once the relay has settled. |
| 2 TestALookupThatNamesNoDaemonGetsMainsAnswerAndNothingIsSentOrPublished | The same race, through `newTargetedMessageHandler`'s real clock. | `newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())`. |
| 3 TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled / `a_broadcast's_create_answers_each_copy's_attempt_pending_at_once` | The relay pins the copy's session before its send. The stall sat at the listener's send, which is too late to stop the pin. So the test's read can already show `session_id: "s-connected"`. | The test holds the relay's lookup of `/v1/registry/s-connected` (`holdLookups`, `listenerLookupPath`). It sets the hold inside the broadcast's write transaction (`beforeDeliveryCommit`) and releases it after it compares the answer with the read. |
| + TestASessionTheListenerHandsToNoDaemonAtTheSendGetsTheListenersAnswer (same file as 2; it was not in the CI list) | The same race as 1 and 2, and it failed in my first run of the whole file (`:455`, pending). Its relay retries a refused send inside `testTakeoverWindow` (750 ms) before it queues. | `newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())`. |
| + TestAMessageToASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply (same file; it was not in the CI list) | The same race, and it failed in my second run of the whole file: `stopped_agent_delivery_test.go:230: an issue message: deliveries = [... SessionID:"", EnvelopeID:nil, State:"pending" ...]`. | `newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())`. |

Main's new evidence: a rerun of 62dda5fc without a compile running beside it passed tests 1 to 3. My controls, below, force the interleaving each fix closes and show the fix closes it. So I kept the three fixes.

## The races the fixes close (interleaving, file:line)

### Tests 1 and 2 (and the sibling): the create's 1 s bound against a slow relay

1. The create commits its delivery intent. Then `awaitRelayOutcome` arms `s.clock().NewTimer(relayOutcomeBound)`, which is 1 s (`delivery_intent_wait.go:14,81`).
2. The relay, beside the server, then claims the attempt, resolves it and sends it. For the sibling, it also retries inside the take-over window (`relay_intent.go:100-106`; `testTakeoverWindow = 750ms` at `server_test.go:242`) before it queues (`relay_comment_intent.go:327-338`). Last, it settles.
3. If step 2 takes longer than 1 s, `case <-bound.C()` fires (`delivery_intent_wait.go:100`). The create then reads once and answers the attempt `pending`, with no envelope.
4. Each test then fails at its first check of the answer: `message_accept_test.go:211` at 62dda5fc (`:214` with my edit); `stopped_agent_delivery_test.go:342/364` at 62dda5fc (`:345/:367` now); and the sibling at `:455` (`:458` now).

Seen in the pod without forcing (first run, four tests): the subtest `an_unheld_role` answered after `elapsed_ms=1793` (db_ms 814) with `State:"pending", SessionID:"gone"`. Its issue create took 2202 ms. The `both_fields_left_out` role message took 2096 ms and answered pending. Both are the CI shape.

`clocktest.Held()` keeps `Now()` on the wall clock, but no timer of the server's fires unless the test moves it, and these tests never move it. So step 3 cannot happen, and the create answers what the relay settled. This package already uses that pattern for writes that must answer only after the relay settles (`agent_message_repeat_test.go:170,382,446`, `closed_issue_writes_test.go:121`, `broadcasts_test.go:743`).

### Test 3: the relay's pin against the test's read

1. The broadcast create resolves s-connected through `GET /v1/registry/s-connected` (`broadcasts.go:121`, then `resolveBroadcastSessions`, then `SessionIncludingStopped`). It writes and commits the copy and its intent (`broadcasts.go:325-347`), and answers with `session_id: ""` (`broadcasts.go:155`).
2. The relay claims the attempt and resolves it through the same GET (`relay_comment_intent.go:212`, then `resolveDeliveryTarget`, `envoy_resolve.go:55`). It writes the session onto the attempt (`recordCommentIntentResolution`, `relay_comment_intent.go:230`) before it sends (`relay_intent.go:97`). The old stall held only that send.
3. If step 2 runs before the test's read (`delivery_intents_answers_test.go:148` at 62dda5fc, `:158` now), the read shows `session_id: "s-connected"` while the answer shows `""`. That is the CI failure.

The fix sets `holdLookups` from inside the write's transaction. That is after step 1's GET and before the intent is visible, so it holds only the relay's GET, and the relay can neither pin nor send until the test has compared.

## Controls that force each race (temporary test-side delays, reverted)

Run A, on the unfixed tests, with forcing changes in the tests (all reverted): a 1.5 s delay before each POST of test 1's listener; a 1.2 s delay before every call to test 2's listener; a 1 s pause between test 3's answer and its read. `-run '^(TestDirectSendTelemetryMatchesAcceptAndCountsOnlyTheCommit|TestALookupThatNamesNoDaemonGetsMainsAnswerAndNothingIsSentOrPublished|TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled)$'`:

```
    message_accept_test.go:217: the v1 Send must return attempt 1 with the listener's envelope ID
--- FAIL: TestDirectSendTelemetryMatchesAcceptAndCountsOnlyTheCommit (8.67s)
    stopped_agent_delivery_test.go:348: an issue message: deliveries = []model.MessageDelivery{model.MessageDelivery{... SessionID:"", EnvelopeID:(*string)(nil), ... State:"pending", ...   (x6, one per subtest)
--- FAIL: TestALookupThatNamesNoDaemonGetsMainsAnswerAndNothingIsSentOrPublished (0.00s)
    (all 6 subtests FAIL)
    delivery_intents_answers_test.go:151: the broadcast answered its copy's attempt   ("session_id": "" answered, "session_id": "s-connected" read, both "state": "pending")
    --- FAIL: TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled/a_broadcast's_create_answers_each_copy's_attempt_pending_at_once (1.15s)
FAIL	github.com/sjawhar/envoy/internal/dispatch/api	21.517s
```

Run B: the same forcing changes, with the fixes in place, plus test 4:

```
--- PASS: TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects (10.12s)
    --- PASS: TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects/issue_replies_alone (0.73s)
    --- PASS: TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects/with_direct_replies (0.37s)
--- PASS: TestDirectSendTelemetryMatchesAcceptAndCountsOnlyTheCommit (14.32s)
--- PASS: TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled (19.86s)
    --- PASS: TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled/a_broadcast's_create_answers_each_copy's_attempt_pending_at_once (1.22s)
--- PASS: TestALookupThatNamesNoDaemonGetsMainsAnswerAndNothingIsSentOrPublished (0.00s)
    (all 6 subtests PASS)
ok  	github.com/sjawhar/envoy/internal/dispatch/api	21.755s
```

## Control patches (Main's method, decision dispatch://INFRA-9373/comment/5be2e673)

Each patch is at `/legion/scratch/tmp/impl/merge2/controls/<TestName>.patch`. It changes the production code under test and nothing else, and `git apply` takes it from the repository root. I ran each one alone through `slot.sh` with `/legion/scratch/tmp/tmp.lemH0rbXZj/ctl/run-control.sh`, which does `git apply`, runs the test by name, then `git apply -R`, so no other slot build compiles the changed tree. All six failed at the test's own assertion, and all six were reverted.

| Patch | Change under test | Run | Result |
|---|---|---|---|
| TestDirectSendTelemetryMatchesAcceptAndCountsOnlyTheCommit.patch | `api/delivery_intent_wait.go:76`: `settleNotices == nil` becomes `!= nil`, so the Send stops waiting for the relay's outcome. | `-run '^TestDirectSendTelemetryMatchesAcceptAndCountsOnlyTheCommit$'` | `message_accept_test.go:214: the v1 Send must return attempt 1 with the listener's envelope ID`, `--- FAIL (0.94s)` |
| TestALookupThatNamesNoDaemonGetsMainsAnswerAndNothingIsSentOrPublished.patch | `api/envoy_resolve.go:96`: `!dispatchenvoy.RoleAnswers(err)` becomes `dispatchenvoy.RoleAnswers(err)`, so a role lookup that names no daemon gets the hand-off instead of main's answer. | `-run '^TestALookupThatNamesNoDaemonGetsMainsAnswerAndNothingIsSentOrPublished$'` | `stopped_agent_delivery_test.go:367: a role message: deliveries = [... State:"queued" ...], want failed "no holder for role ..."` (x3) and `:392: role:legion-othr-othr-1-reviewer mention delivery = ... State:"queued"` (x2). The 5 role subtests FAIL (`an_unheld_role...` among them). The session-only subtest passes. |
| TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled.patch | `api/broadcasts.go:350`: the create's answer names the copy's session, which the stored attempt does not hold. | `-run '^TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled$/^a_broadcast'` | `delivery_intents_answers_test.go:160: the broadcast answered its copy's attempt` (`"session_id": "s-connected"` where the copy reads `""`). The broadcast subtest FAILs (0.52s). |
| TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects.patch | `api/unread_replies.go:43`: the unread count reads replies by `'user'` instead of by `'session'`, so the session's direct replies are not counted. | `-run '^TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects$'` | `agent_messages_access_test.go:158: agent state as alice: unread 0, want 1` and `agent mark as alice: want unread 1` (same for bob). `issue_replies_alone` PASS, `with_direct_replies` FAIL. |
| TestASessionTheListenerHandsToNoDaemonAtTheSendGetsTheListenersAnswer.patch | The same change as the first patch. | `-run '^TestASessionTheListenerHandsToNoDaemonAtTheSendGetsTheListenersAnswer$'` | `stopped_agent_delivery_test.go:458: an issue message: deliveries = [... State:"pending" ...]`. Both subtests FAIL. |
| TestAMessageToASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply.patch | The same change as the first patch. | `-run '^TestAMessageToASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply$'` | `stopped_agent_delivery_test.go:232: an issue message: deliveries = [... SessionID:"", EnvelopeID:nil, State:"pending" ...]`, `--- FAIL (0.97s)` |

Test 4's red reason at the unfixed head is the CI one, reproduced in the pod: `agent_messages_access_test.go:148: reply to alice: 404 {"code":"MESSAGE_NOT_FOUND","error":"message not found"}`. A throwaway probe of the same setup (now deleted) printed `filled: false`, the viewer above, `parties: [person:alice session:s1]`, `sight: false`, `session clause: false`, `session content clause: false`, then `reply: 404 MESSAGE_NOT_FOUND`.

## Files changed (all in packages/envoy/internal/dispatch/api/)

- `agent_messages_access_test.go`: in `TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects`, the session's direct replies are `seedExec` inserts into `comments`, with a comment that says why. Nothing else changed.
- `message_accept_test.go`: `TestDirectSendTelemetryMatchesAcceptAndCountsOnlyTheCommit`'s server gets `clock: clocktest.Held()`, with a comment; one import added.
- `stopped_agent_delivery_test.go`: `TestALookupThatNamesNoDaemonGetsMainsAnswerAndNothingIsSentOrPublished`, `TestASessionTheListenerHandsToNoDaemonAtTheSendGetsTheListenersAnswer` and `TestAMessageToASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply` use `newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())`, each with a comment; one import added.
- `delivery_intents_answers_test.go`: `requireBroadcastAnswersPendingAtOnce` replaces the send stall with a hold of the relay's lookup, set in `rig.served.beforeDeliveryCommit` and reset by `defer`, with a comment.

No assertion is weakened or removed, and no test is skipped or deleted. Main marked tests 2 and the sibling "If this test fails because it is brittle, delete it"; I fixed the cause instead.

## Final runs (fixed tree, no forcing changes)

`gofmt -l` on the four files prints nothing.

The whole file's tests, by name list, one go test run per file:

```
== message_accept_test.go (11 tests) exit=0
--- PASS: TestAcceptRecordsAPersonsFreshAttemptAsTheSessionsTurnOnce (5.19s)
--- PASS: TestAcceptDuringTheSendLeavesTheSettleItsReceipt (5.77s)
--- PASS: TestAcceptRefusesASendDispatchCouldNotDeliver (9.27s)
--- PASS: TestAcceptTakesTheAuthorsOwnRetryHoweverTheirLoginIsCased (10.89s)
--- PASS: TestDirectSendTelemetryOmitsKeyedReplayIDs (8.29s)
--- PASS: TestDirectSendTelemetryMatchesAcceptAndCountsOnlyTheCommit (9.33s)
--- PASS: TestAcceptAClaimAndAReplyOfOneAttemptAllLand (17.24s)
--- PASS: TestConcurrentAcceptsOfOneAttemptLetExactlyOneWin (8.23s)
--- PASS: TestEveryPathThatOpensAnAttemptRecordsWhoAskedForIt (22.46s)
--- PASS: TestAcceptRefusesAMessageThatIsNotAPersonsDirectMessageToTheSession (22.46s)
--- PASS: TestAcceptRefusesEveryAttemptThatIsNotAPersonsFreshLatestDeliveryToThisSession (29.49s)
ok  	github.com/sjawhar/envoy/internal/dispatch/api	29.753s
== delivery_intents_answers_test.go exit=0
--- PASS: TestAMessageAndARetryAnswerTheOutcomeTheRelaySettled (6.31s)
ok  	github.com/sjawhar/envoy/internal/dispatch/api	6.541s
== agent_messages_access_test.go (4 tests) exit=0
--- PASS: TestAgentMessageListKeepsDirectConversationsWithPrivateProjects (5.49s)
--- PASS: TestAgentMessageListRespectsIssueVisibility (6.74s)
--- PASS: TestAgentUnreadCountsOnlyDirectRepliesWithPrivateProjects (7.33s)
--- PASS: TestAgentReadsKeepTheVisibilitySnapshot (8.03s)
ok  	github.com/sjawhar/envoy/internal/dispatch/api	8.569s
```

`stopped_agent_delivery_test.go` (4 tests):
- First run, before either sibling fix: `TestASessionTheListenerHandsToNoDaemonAtTheSendGetsTheListenersAnswer` failed at `:455` with `SessionID:"stopped-1", EnvelopeID:nil, State:"pending"`. The other three passed.
- Second run, after that fix: `TestAMessageToASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply` failed at `:230` with a pending answer. The other three passed: the two fixed tests, all of their subtests included, and `TestAMention...`.
- Third run, after both fixes:

```
--- PASS: TestAMentionOfASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply (7.88s)
--- PASS: TestAMessageToASessionWhoseReadSaysHandoffIsSentThereAndTakesItsReply (8.50s)
--- PASS: TestALookupThatNamesNoDaemonGetsMainsAnswerAndNothingIsSentOrPublished (0.00s)
    (all 6 subtests PASS, an_unheld_role,_its_answering_field_left_out among them)
--- PASS: TestASessionTheListenerHandsToNoDaemonAtTheSendGetsTheListenersAnswer (0.00s)
    --- PASS: .../the_listener_refuses_the_send (9.08s)
    --- PASS: .../the_listener_only_stores_the_send (8.90s)
ok  	github.com/sjawhar/envoy/internal/dispatch/api	17.891s
```
After all six control runs, `jj diff --stat packages/envoy/internal/dispatch/api/` lists only my four test files (33 insertions, 8 deletions).

No production code changed, so no other test is reached by a change of mine.

## Concerns

- Other tests share the same 1 s real-clock race but did not fail in CI or in my runs, so I left them as they are: `TestDirectSendTelemetryOmitsKeyedReplayIDs` (it checks the envelope in the create's answer) and `TestAcceptDuringTheSendLeavesTheSettleItsReceipt` (AcceptKey reported its flake). Holding the clock in `newTargetedMessageHandler` itself (`messages_test.go`, outside my scope) would close the race for every caller.
- Test 4 now writes the session's direct replies as rows, so it no longer runs the reply route for a direct post. That route's refusal of the shared agent token, while a project is private, is release 1's own rule (`9bcfece520`), and main's test made the same move.
- I did not check the claim that test 4 passed at f96c9e00 (`9bcfece520` is f96's parent). ApiFix's passing run used a tree from before `9bcfece520`, where `sightCommentStatement` still passed every direct post.
