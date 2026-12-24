# TwoBuildSuitePort: report, round 4 at 62dda5fc

Status: DONE_WITH_CONCERNS. One failure (5) is a production defect, fixed in `outbox/intents.go`. Main approved this file and its test file for this round. The two-build tests cannot run in the pod, so none of their changes has been run. The outbox unit tests ran in the pod.

Spec note: the brief names `spec24.md`, which does not exist. I read the approved spec v37 (`/legion/scratch/tmp/plan9373/spec-v37.md`, the same md5 in each copy) and `plan-latest.md`.

## Production defect first (failure 5)

`TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce`, previous target. The test does not leave a stale registration. Release 1 never looks again once the base's row lapses.

Evidence, in order:

1. The base `854c264ee3aa` has no delivery intents. `git grep delivery_intents 854c264ee3aa -- …/migrations` finds no table; it first appears in `a8f01faa` as `20261222210717_delivery_intents`. So its message attempt is left with no intent. The mirror carries it into a moved comment.
2. After the SIGKILL, the base's `server_processes` row counts as live for `processes.LiveWindow` (15 s, `processes/processes.go:74`). Release 1's first intent pass runs as soon as it takes the hold, inside that window. `readOwedAttempts` (`outbox/intents_adoption.go:201`) therefore leaves the carried attempt to the base, because `$3` is `EarlierCommentPosts` = true. The comment arm has no such rule, so the mention went out. This matches the evidence: only the key `…:session:twobuild-intents-one:steer` was sent.
3. The adoption then runs only on its own timer (`intents.go` intentPasses: `adopt = adoption.took > 0`; only `adoptDue` sets it again). With the earlier build live, `nextAdoptableAttemptSQL` arms that timer at `created_at + 48 h`. With it lapsed, the filter `owed > $1` arms nothing. The relay timer leaves out every intent that `leftToEarlierBuildOf` names. Nothing wakes the pass when an earlier process ends (`lease.go` listen: only notices, batches and a new connection wake it). Release 1 waited 800+ s and sent nothing (`--- FAIL … (922.50s)` in `jobs-62dda5fc/go-reached.log`).
4. Spec v37, line 307: release 1 "adopts a carried pending attempt that has no intent under the message's key, once the live processes (`processes.Live`) list no process of a build before release 1". Line 315 says the same: it waits "until the last base process ends".

Fix (`packages/envoy/internal/dispatch/outbox/intents.go`):
- New constant `earlierBuildRecheck = 15 * time.Second`, equal to one live window.
- The one statement of `nextIntentPass` also reads two booleans:
  - whether a pending intent is left to the earlier build (`leftToEarlierBuildOf`);
  - whether a moved post has a pending attempt with no intent that is younger than `earlierBuildHold` while `$2` is true.
- When either is true, the relay timer or the adoption timer is capped at `earlierBuildRecheck`. The 48 h bound, the back-off and the `since` rule are unchanged. When nothing is held, no timer is added. With `EarlierCommentPosts` false, both new reads answer false through the `$2::boolean and …` guard.
- Doc comments of `intentPassDue`, `nextIntentPass` and `intentPasses` updated.

The fix reaches:
- Production: `nextIntentPass` has one caller, `intentPasses` (`intents.go`). `Deps.EarlierCommentPosts` is set only by `cmd/dispatch/startup_outbox.go:57-58`, so the change acts only in a process wired by cmd/dispatch while a pre-release-1 process is live. It reuses `leftToEarlierBuildOf` and `attemptHasIntentSQL` unchanged.
- Outbox tests: `TestAnExistingIntentWaitsForAnOldSendersClaimToLapse` calls `nextIntentPass` directly. Every test that runs the loop through `runRelay` reaches it with `EarlierCommentPosts` nil, so its timers are unchanged.
- Two-build tests: `TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce`, and the release_one rows `TestACarriedPendingAttemptIsSentOnceUnderItsMessageKeyAfterTheBaseStops` and `TestReleaseOneHoldsABaseMessageUntilTheBaseEnds`. Those release_one rows show the same gap; I did not edit them.

New unit test, `outbox/release_one_sender_test.go`: `TestReleaseOneTakesWhatItLeftAnEarlierBuildOnceItEnds`.
- With nothing held, no timer is armed.
- While the earlier build is live, the pass sends neither the base message intent nor the carried attempt, and adopts nothing. `nextIntentPass` then arms both timers within `processes.LiveWindow`.
- Once the earlier process is removed, the next pass adopts the carried attempt and sends both, each once under `<id>:steer`.

Commands, run in the pod through the slot:

```
/legion/scratch/tmp/impl/slot.sh env GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -count=1 -run '^TestReleaseOneTakesWhatItLeftAnEarlierBuildOnceItEnds$' ./internal/dispatch/outbox
```

Red, before the fix, which is the reverted state:

```
--- FAIL: TestReleaseOneTakesWhatItLeftAnEarlierBuildOnceItEnds (0.73s)
    release_one_sender_test.go:406: the next intent pass is {relay:0 relaying:false adopt:172499978035000 adopting:true} while it leaves the earlier build a message intent and a carried attempt, want its relay and its adoption armed within a live window (15s): no notice comes when that build's process ends
FAIL	github.com/sjawhar/envoy/internal/dispatch/outbox	1.188s
```

Green, after the fix. The same command with `-v`, with the new test plus every outbox test that covers `nextIntentPass` or the adoption: `TestTheRelayGivesUpNoIntentBeforeItsBound`, `TestReleaseOneRelaysNoMessageIntentWhileABaseProcessIsLive`, `TestReleaseOneLeavesAMovedPostsAttemptToTheBaseWhileItIsLive`, `TestAnAttemptWithAnIntentOfEachKindIsPublishedOnce`, `TestOnlyTheLatestAttemptOfAMovedPostIsSent`, `TestReleaseOneHoldsNoIntentBehindABaseIntent`, `TestACarriedPostsAttemptFrameIsBuiltFromItsRow`, `TestAPendingAttemptAnOldBuildLeftIsFinishedOnce`, `TestAnAttemptAnOldBuildLeftIsAdoptedOnceItsClaimLapses`, `TestAnExistingIntentWaitsForAnOldSendersClaimToLapse`, `TestAnOrdinaryPassRunsNoAdoptionRead`, `TestAPassThatCanSettleNothingWaitsRatherThanRunningAgainAtOnce`, `TestAnIntentPastItsBoundGivesUpAndTheLaterOnesGoOn`, `TestADirectMessageBehindABackedOffOneWaitsForItsRetry`, `TestALaterDirectMessageWaitsForAnEarlierOneWhoseEventIsNotPublishedYet`:

```
--- PASS: TestReleaseOneTakesWhatItLeftAnEarlierBuildOnceItEnds (4.66s)
… all 16 --- PASS …
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/outbox	20.578s
```

The two-build test is unchanged, apart from its header comment, which now says what release 1 does while the killed process still counts as live. With the fix, release 1 should send the carried message within about one live window after the killed base's row lapses. Not run: it needs a build Job.

## Each failure, cause and change

### 1. `TestEveryVersionThePreviousReleaseWroteReadsBackTheSame`, `TestEachBuildReadsEveryVersionTheOtherWrites` (both targets)

Cause: `awaitNothingOwed` (`twobuild_versions_test.go:293`) asked `refs.ItemsOwedWindows` for `refs.ItemMessage`. Release 1 refuses that kind (`refs/item_blocks.go:44-51`). Release 1's own port of the same counts, `cmd/dispatch-seed/settle.go:155-161,224`, reads comments and asks only.

Decision: once release 1's migrations have run, the block state's pair trigger keeps a stored message's index debt and window debt on its comment twin (spec v37 "A moved post's index"). So the comment list covers each moved post. Neither test writes a message before the migrations. Both test bodies hold no `/messages` call and no `messages` row.

Change:
- The loop now asks `{ItemComment, ItemAsk}`.
- `owedWork` drops the `message_block_state` term, as the seed's `owedWorkCounts` does.
- The comments say why.

### 2. `TestTwoBuildsWriteTheSameBlockRowsForABodyThatStartsWithAByteOrderMark` (both targets)

Cause: the message rows read `messages` and `message_block_state` (line 115). A release-1 writer stores the message as an issue comment with no message side. The failing write was the previous build in the same target and the current build in the previous target.

Change (`twobuild_item_blocks_test.go`):
- New `commentItems` and `messageItems` kinds.
- `markItem` gains `stored` (the kind its writer stored it as) and `twin`.
- A release-1 writer's message is read, waited on and served as a comment (`GET /api/v1/comments/{id}/blocks`, `comment_blocks`).
- A base writer's message is read from the message side and served at `/messages/{id}/blocks`. Its comment twin's rows must equal the message's rows, which checks the mirror.
- `readStoredBlockRows` takes `(kind, id)`.
- The byte-order-mark assertions are unchanged.

### 3. `TestTwoBuildsReadEachOthersSendsToAStoppedLegionAgent` (both targets)

Cause: line 252 read `message_deliveries` for the current build's message. Release 1 writes `comment_deliveries` under the same id. Later steps would also have met the base's `/issues/{key}/messages` list, which does not hold a release-1 post, and the base's message reply route, which answers 404 for one.

Change (`twobuild_stopped_agent_test.go`):

| Step | Message written as a comment (release 1) | Message written as a message (base) |
| --- | --- | --- |
| Outcome read | `comment_deliveries` | `message_deliveries`; its comment twin's attempt must be equal (the mirror copies `envelope_id`, `state`, `error`, `session_id`: `20261223091100:532-549`) |
| Served by both builds | `GET /issues/{key}/comments` | `GET /issues/{key}/messages`, as before |
| Agent's reply through the other build | `POST /api/v1/comments/{id}/reply` with `target` | `/messages/{id}/reply`, as before |
| Answered check | `reply_id` in the comment list | `reply_id` in the message list |

`mentionDeliveriesOn` now also reports `answered`.

The rule from spec bullet 1 of "Costs while the base serves" does not apply to this row. The previous build starts first and holds the `dispatch-outbox` hold throughout; both builds name it the same (`outbox/lease.go:22-23`). The base `854c264ee3aa` sends its message's first attempt inside the create request (`createStoredMessage` doc in its `api/messages.go`). So no release-1 process ever holds the base's message, and the previous build's row asserts what that build records. The test comment says so.

### 4. `TestThePreviousReleaseSendsNoDeliveryThisReleaseCommittedAgain` (previous target). Departs from plan line 272.

The plan expects "its own answer to a missing message". The unguarded base never reaches a missing-message lookup.

- **Header first.** `854c264ee3aa:packages/envoy/internal/dispatch/api/request_keys.go:1308` (`answerHeldKey`, case `keyRecovered`) sets `Idempotency-Replayed: ?1` before it calls `route.replay`.
- **The message.**
  - The replay is `replayIssueMessage` → `recoveredMessage` (`854c264ee3aa:…/api/messages.go:225-245,270-281`), which calls `loadMessage(ctx, pool, "", point.MessageID)`.
  - Release 1's recovery point names `comment_id` only, never `message_id`: `api/messages.go:212-217` and `api/comment_create.go:749`. The migration `20261223091123_request_keys_mirror.up.sql` says: "release 1's own points name comment_id alone".
  - So `MessageID` is `""`, and `messageByIDSQL` (`messages.go:1548-1559`) fails on the empty uuid with SQLSTATE 22P02.
  - The base's `writeHandlerError` (`854c264ee3aa:…/api/handler_errors.go`) maps only `pgx.ErrNoRows` to 404. Every other error is 500 INTERNAL.
  - Result: **500 INTERNAL, marked replayed.**
- **The broadcast.**
  - `replayBroadcast` (`854c264ee3aa:…/api/broadcasts.go:334-354`) reads the `broadcasts` row, which release 1 still writes.
  - `loadBroadcastRecipients` (`:809-814`) reads the copies `from messages where broadcast_id = $1`. Release 1 wrote its copies as comments, so it finds none.
  - `sendOwedBroadcastRecipients` (`:664-684`) then has nothing to send.
  - Result: **201, marked replayed, the broadcast's id, `recipients: []`.**
- **Not a release-1 defect.** The 500 comes from the base reading the recovery point that spec v37 line 301 prescribes. That spec line gives the guard the job of answering it with 503.

Change:
- The unguarded branch now asserts the message's 500 INTERNAL with `?1`, and the broadcast's 201 with `?1`, its id and no recipient.
- The guarded branch is kept: 503 RECOVERY_UNREADABLE, no header. The message's answer decides which branch applies, and the broadcast must answer as the same build.
- The same-build branch is kept, and now also checks the broadcast's id against the first post.
- "Nothing written" (`postCountsOf`) is unchanged. "Nothing sent" is the existing `!knowsIntents` span, which is true for 854.
- Comments updated, including the base's message Retry, which finds no message.

### 5. `TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce`

Production fix above.

## Other message reads in `twobuild_*_test.go`, ported or kept

| File | Read | Decision |
| --- | --- | --- |
| `twobuild_deliveries_test.go` | `postCountsOf` (counts `messages`) | Kept: it proves nothing is written on either side. |
| `twobuild_deliveries_test.go` | `ageOwedDeliveryAttempts` (updates `message_deliveries`) | Kept: it ages the base's own attempts, and the mirror keeps the twins equal. |
| `twobuild_deliveries_test.go` | `pendingMessageOfIssue` | Already read comments. |
| `twobuild_deliveries_test.go` | The previous build's message Retry | Comment updated. The test asserts only that it answers below 500. |
| `twobuild_cli_test.go`, `twobuild_seed_test.go`, `twobuild_pairs_test.go`, `twobuild_documents_test.go`, `twobuild_excerpts_test.go`, `twobuild_consumption_test.go` | none | Nothing to port. |

No `twobuild_release_one_*_test.go` file was edited.

## Files changed

- `packages/envoy/cmd/dispatch/twobuild_versions_test.go`: failure 1.
- `packages/envoy/cmd/dispatch/twobuild_item_blocks_test.go`: failure 2.
- `packages/envoy/cmd/dispatch/twobuild_stopped_agent_test.go`: failure 3.
- `packages/envoy/cmd/dispatch/twobuild_deliveries_test.go`:
  - failure 4;
  - header comments for failure 5;
  - new shared helper `(*twoBuilds).previousWritesComments`. It reports whether the previous build's solo database holds `server_process_comment_posts`, so it is true for a release-1-or-later previous build. Items 2 and 3 use it. It clones the solo template, so rows call it before `dispatchSlots.reserve`. No other helper file changed.
- `packages/envoy/internal/dispatch/outbox/intents.go`: the production fix.
- `packages/envoy/internal/dispatch/outbox/release_one_sender_test.go`: the new unit test.

## Checks

- `gofmt -l` on all six changed files: no output.
- Outbox unit tests: red, then green, as pasted above.
- `go vet -tags twobuild ./cmd/dispatch`: not run (pod rule). The implementer runs it on a Job.

## Controls (`/legion/scratch/tmp/impl/merge2/controls/`)

`git apply --check` passes for each on the working copy.

| Patch | Change | Assertion it should fail at |
| --- | --- | --- |
| `TestReleaseOneTakesWhatItLeftAnEarlierBuildOnceItEnds.patch` | Removes the `earlierBuildRecheck` cap in `nextIntentPass`. | `release_one_sender_test.go:406` (relay not armed; adoption at about 48 h). Already seen red. |
| `TestThisReleaseSendsEachDeliveryThePreviousReleaseLeftOnce.patch` | Same patch. | Previous target, `twobuild_deliveries_test.go` wait "this build to finish the deliveries the previous release left" (the original failure). This depends on timing: release 1 must take the hold within the killed base's 15 s live window, as it did in the failing run. |
| `TestThePreviousReleaseSendsNoDeliveryThisReleaseCommittedAgain.patch` | `comment_create.go:749`: the recovery point also names `message_id`. | Previous target, the message row "want 500 INTERNAL marked replayed": the base then finds no message row and answers 404. The same target does not fail, since release 1 reads `comment_id` first. |
| `TestTwoBuildsWriteTheSameBlockRowsForABodyThatStartsWithAByteOrderMark.patch` | `itemblocks.Split` drops a leading U+FEFF (the test's own negative control). | Previous target: "want the same rows for one body". Same target: "its first block … does not start with the body's U+FEFF at offset 0". |
| `TestTwoBuildsReadEachOthersSendsToAStoppedLegionAgent.patch` | `comment_queries.go` `addCommentSideRow` serves each comment-list delivery with no session. `hydrateCommentSides` → `scanCommentSideTables`; `listComments` is in this file. | Both targets: "the current build serves the current build's message to session:stopped-agent-1, stored as a comment, as … want one attempt …". |
| `TestEveryVersionThePreviousReleaseWroteReadsBackTheSame.patch` | `artifacts.go:1431`: the version read answers an empty `markdown`. | Previous target: the manifest comparison (the current build's version answer differs, naming the route). Same target: `:813-815` (the text at the cut is not version 3's text). |
| `TestEachBuildReadsEveryVersionTheOtherWrites.patch` | Same patch. | `:1288` "want it to hold" (both targets); also `:1276` in the previous target. |

## Not done, departures, unsure

- No two-build test has run. They need the build Job.
- I did not run or compile `go vet -tags twobuild` (pod rule).
- Departure: failure 4 now asserts the unguarded base's 500 and 201 replays, not "a refusal of a missing message" as plan line 272 words it. Evidence is above.
- Not sure:
  - What the base's comment callback answers for release 1's issue comment (row 3A). I expect 201, by the route's `Shape` at 854.
  - That release 1's message-route list serves a moved post's attempt with the same `state` and `session_id` (row 3B). This path had never run before, since the test stopped at row A.
  - Whether the control for test 5 fires when release 1 starts more than 15 s after the kill.
- No other test file in the repository was changed.

## Follow-up at 4084d831: the block card of a base-written message (previous target)

Failure: `twobuild_item_blocks_test.go:453` in run `20261224T012543Z-4084d831ce4e-90a5`. For each base-written message, the previous build answers the block card `dispatch://MARK4X3ER4-1/comment/<id>#b-bN` with text `""` and no tree. The current build answers the block's text.

Which build answers what:
- The ref is the current build's. Release 1's comment-backed `GET /api/v1/messages/{id}/blocks` names a moved post's blocks by its comment address.
- The previous build, 854, answers the empty card. It reads a comment block's current text from `comment_block_texts` alone, with no body fallback: `854c264ee3aa:packages/envoy/internal/dispatch/refs/item_block_nodes.go:231-239`. Its body split (`:241-253`) serves message blocks only.
- So this is not a read that 854 cannot answer for a comment URI. 854 answers comment block cards, and it answered them for the comments in this same test.

Why the comment twin has no text yet:
- The mirror does not write `comment_block_texts` for a twin. In the base's write transaction it queues a row of `comment_block_texts_owed`: `mirror_carried_revision`, `packages/envoy/internal/dispatch/store/migrations/20261223091100_mirror_functions.up.sql:206-222`, insert at `:218-220`.
- Release 1's texts arm writes the text later: `drainMovedBlockTexts`, `packages/envoy/internal/dispatch/docs/moved_block_texts.go:73`, called from the block-index tick at `docs/block_index.go:341`.
- That tick runs only in a period that release 1's process wins. The lease `"block-index"` is exclusive per period (`docs/block_index.go:52,134`, `duty/ticker.go:104-130`), and the interval is 30 s (`docs/block_index.go:43`).
- The test reads the card as soon as the message side's index has settled (`waitForItemIndexed`). The base settles that inside its own write. So the read comes before any texts drain, and 854 has no row to read.
- Release 1's own readers split the body when a text row is missing (spec v37 l.268: "release 1 adds that fallback to the five comment readers of block texts"). That is why the current build shows the text.

Classification under your rule: this is the mirror not carrying `comment_block_texts` for a twin, so I report it and stop. No code changed for it.

Nuance for the decision:
- Spec v37 l.268 makes this asynchronous by design. "SQL cannot split a body as `itemblocks.Split` does", so the copy and the mirror only queue `comment_block_texts_owed`.
- The spec lists the matching cost only for release 1's pinned reads (l.326-327).
- It lists no cost for a base process reading a moved post's comment block card, current text included, before the drain. Until then a base tab shows an empty card for such a block. That lasts about one block-index period that release 1 wins, longer while the copy's backlog drains.

Options:
- (a) Accept and list it as a cost of the base, then make the row wait until `comment_block_texts_owed` holds no row of the twin before the cross-build reads. Test-only change; I recommend it if the architect accepts the cost.
- (b) Make the base's read correct at once. That needs the text written in the base's transaction, which SQL cannot split. Or a base-side fallback, which 854 lacks and the guard does not add. Either is a spec change.

### Change after the architect's decision (dispatch://INFRA-9373/comment/2da7120c, option (a))

`twobuild_item_blocks_test.go`, 27 lines added and 1 removed against 4084d831:
- New `waitForTwinTextsRecorded`. It polls `select count(*) from comment_block_texts_owed where comment_id = $1` until it reads 0, and on a give-up prints both processes' output, as `waitForItemIndexed` does.
- The test calls it after `waitForItemIndexed` for each item with `twin` set, a message a build before release 1 wrote, before any cross-build read.
- The rows comparison (`readStoredBlockRows`, and the twin's rows against the message's) and every read assertion are unchanged.
- The test's doc comment names the wait.

The control stays valid. `TestTwoBuildsWriteTheSameBlockRowsForABodyThatStartsWithAByteOrderMark.patch` changes only `itemblocks/split.go`, and `git apply --check` still passes. Under it the wait still ends: the texts arm deletes each queued revision whatever its split matches (`docs/moved_block_texts.go:212`). So the previous target still fails at "want the same rows for one body", and the same target, which has no twin, still fails at "does not start with the body's U+FEFF at offset 0".

Checks run:
- `gofmt -l packages/envoy/cmd/dispatch/twobuild_item_blocks_test.go`: no output.
- `git diff 4084d831ce4e8f91af530aff139a6d524ec26a46 -- packages/envoy/cmd/dispatch/twobuild_item_blocks_test.go | grep '^+' | /opt/legion/bin/legion leak-check text diff`: exit 0.
- Not run: the test itself (two-build Job).

Keyed-repeat row (failure 4): the architect accepted it as written.
