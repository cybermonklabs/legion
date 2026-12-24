# TwoBuildRowsFix report (round 4, head 62dda5fc)

**Status: stopped at the request budget, partway through.** The section just below is where I stopped. The older sections follow it.

## Where I stopped

**Run rowsfix-r2-guard** (20261224T015955Z-4084d831ce4e-0959; guard pin c7a4dcd6; patch applied, per `patches-applied.txt`). Log: `merge2/jobs-rows/rowsfix-r2-guard.art/out/labels/bazel.log`.

| Row | Status | Attempt |
| --- | --- | --- |
| a_base_write_after_the_migration_shows_at_once_on_release_one | PASSED | 20.9 s |
| the_base_fails_and_doubles_no_release_one_post_while_it_holds_the_publisher (part A) | PASSED | 38.1 s |
| a_base_plugins_answer_to_a_direct_post_is_refused_on_the_base | PASSED | 14.6 s |
| a_base_takes_the_role_holders_answer_to_a_moved_reply_after_a_rollback | PASSED | 34.3 s |
| an_answer_that_meets_a_base_process_reaches_release_one | PASSED | 34.5 s |
| the_carried_history_reads_on_the_head_alone | FAILED: search want, vector copy wait | 45.8 s |
| a_base_written_role_message_takes_its_owner_on_reach_from_the_base | FAILED: H's answer lacked target (fixed since) | 23.0 s |
| a_base_written_role_message_takes_its_owner_on_reach_after_the_base_stops | FAILED: parties before census (production candidate), target (fixed since) | 22.2 s |
| a_base_written_role_message_takes_its_owner_on_reach_from_a_kept_attempt | FAILED: no kept send | 46.0 s |
| a_kept_role_copys_end_is_settled_by_release_one | FAILED: no kept send of the SQL role message | 45.2 s |
| a_base_noded_direct_post_resolves_on_the_head_before_and_after_the_census | FAILED: the base's census never writes the node | 46.6 s |
| the_base_search_and_reads_give_no_text_of_a_direct_post | FAILED: the base's search fill did not finish in time | 46.0 s |
| a_base_message_retry_of_a_moved_post_is_published_once_under_one_key | FAILED: budget (a SIGTERM wait at :827) | 46.8 s |
| a_killed_heads_sends_are_finished_once_after_a_rollback | FAILED: timed out at 53 s | 54.4 s |
| the_base_doubles_no_release_one_post_once_release_one_holds_the_publisher_and_after_a_rollback (part B) | FAILED: the template took 34 s on this Job, so the setup outran the budget | 48.2 s |

**Findings from that run:**
- **Point (1) settled.** With the post kept ownerless, S's session token is refused by id, by prefix and by reference, and the person reads it. The by-prefix rule (`refs/prefix.go:348-353`) shows no defect.
- **Production defect candidate, reported to Main.** Release 1 naming H does not rewrite the node's parties in the same transaction, as spec v37 line 255 says it should. `moveCarriedOwner` (`api/relay_comment_intent.go:390-398`) only calls `mirror_move_owner` (`20261223091100_mirror_functions.up.sql`), which records `comment_owner_moves`. Parties change only at the next census tick (`graphcensus/comment_pass.go:51-174`). Row: after_the_base_stops at `:2048`. The row is unchanged.
- **Want conflict for the architect.** The carried history row (`:2479`) wants the person and S to find the moved direct message by search. At 4084d831 neither does. Spec v37 line 255 says search leaves out every comment with no issue and no document. No want changed.
- **The kept variants are open.** The base's relay logs `dispatch outbox: relay delivery intent … error="ownerless event requires session target"` for the SQL-seeded role message (`c7a4dcd6:events/broker.go:442-466`, `agentEventSessionID`; the same at `a8f01faa:events/broker.go:288`). So the base never publishes it for a holder to keep. Not yet resolved: whether the SQL seed's shape (an intent with no event) is what the base really leaves, or whether the base cannot send a role message on no issue at all.
- **Fixed after the run, not yet rerun:** H's direct-replies answer in the role rows now names `target: role:R` (the run gave 400 MENTION_INPUT, `:2057`).
- Template boots of 20 to 34 s on this Job eat most of each row's 45 s.
- More control patches: `a_base_write_after_the_migration_shows_at_once_on_release_one.patch` (the dismissal mirror carries no insert) and `a_base_message_retry_of_a_moved_post_is_published_once_under_one_key.patch` (a carried Retry sends under the mention's key).
- **Diagnostic still running at the stop:** rowsfix-diag-vp2 (run-alone at 33e9d110 with `/legion/scratch/tmp/tmp.5mYwevnV7F/diag-vector-pass-timeline.scratch.patch`). Its output will be at `merge2/jobs-alone/rowsfix-diag-vp2.art/out/labels/bazel.log`; the `diag` lines give X's timeline.
- **Cause not yet proven from logs:** the base's block-index pass runs once at start, then every 2 s while a batch is full, else every 30 s (`a8f01faa:docs/block_index.go:121-122,165-171`). The embed scan is woken by its insert notice (`embedqueue/queue.go`). The active-identity rule (`embedqueue/active.go:37-80`) lets the base embed once it is the earliest live carrier.
- **Rows to move (not moved; send Main their times first):** none decided yet. The candidates are the ones that wait on base passes: the four index rows, base_settle, drained_by_both, migration_carries, base-noded, block cap (the base's search fill), retry, killed-heads, carried history.

**After Main committed dff3e74e (working copy, not yet run; use run-rows2.sh from now on):**
- The carried history row has the architect's want (dispatch://INFRA-9373/comment/dbb776c8 (b)). Under each of the four readers, a search for the moved direct message's words finds nothing, at the present and at the cut, run after the vector copy is done so the meaning arm has vectors. The moved issue message is still found, with a meaning hit carrying a block_id. The new `releaseOneSearchAt` adds `as_of`. The row's doc is updated. **The control for this changed want is not yet written:** search would have to find a comment with no issue and no document.
- The listener stand-in now answers an unclaimed role with `Answering: true` (`twobuild_release_one_harness_test.go:330-336`). Without it, both builds fail a send to an unheld role instead of publishing it for keeping (`unheldRoleTarget` in `api/envoy_resolve.go`, the same at a8f01faa `:96` and c7a4dcd6 `:258-267`), so the kept rows (row 27, the kept-attempt role row, kept_role_copys_end) could never see a kept send.
- Open on the kept rows: the base's relay error `ownerless event requires session target` (`events/broker.go:442-466` at c7a4dcd6). The kept-attempt row logged it 32 times for one intent (e49d2882…), the from-the-base row once. Which intent it is has not been checked.
- Row (13), the parties read right after release 1 names H, stays as written. OwnerPartiesFix owns the production fix.

## Continuation progress

**Item 3, frames fixture (point 3):**
- `storetest/message_shapes.go` `actor()` now gives a person's actor `"proven": true`, as the base pin stores the actor its header identity resolves to (`a8f01faa:api/server.go:2318`, `Proven: true`). The row's own role-message seed (`releaseOneRoleMessage`) writes the same author.
- Store tests that read the shapes, run by name through slot.sh: `ok github.com/sjawhar/envoy/internal/dispatch/store 226.923s`. The 11 tests: TestEachMessageShapeIsCarriedIntoItsComment, TestTheCopyMakesARowAnEarlierTriggerCarriedEqual, TestTheCopyWritesNoMessageSideRow, TestAWriteThatCommitsDuringTheCopyIsKept, TestTheCopyCarriesEveryMessage, TestTheCopyOwesNoBlockOfAMovedPost, TestNoMirrorCarriesBeforeItsArm, TestEveryWriteToAMovedPostReachesTheOtherSide, TestABaseWriteToAMessageTheCopyHasNotReachedCarriesItWholeFirst, TestABaseReplyToAMessageTheCopyHasNotReachedCarriesItsParentFirst, TestEveryFunctionOfThisReleaseRunsWithAnEmptySearchPath.
- Regenerated through the writer: `slot.sh … go -C packages/envoy test -count=1 -run '^TestReleaseOneWritesNoMessage$' ./internal/dispatch/api -args -update` gave `ok … 15.661s`. Every person actor in the fixture now carries `proven: true`, the carried direct and carried role frames included (actor, payload.author, deliveries[].requested_by).
- The guard's edge rule accepts the member. `dispatchDirectPost` checks only the event's top-level keys (`directMessageEventKeys`, `c7a4dcd6:packages/envoy/cmd/listener/edge_frames.go:474`) and the payload's (`directPostKeys`, `:519-521`; checked at `:546-570`). It never reads inside `actor` or `author`.
- The base's frozen reader accepts it too: `packages/contracts/fixtures/base-dispatch-frame-schema.json` gives `event.actor` `additionalProperties: {}` and lists `proven: boolean` on the author objects (`:177`, `:223`).

**Item 4, the two defects, causes:**
- **Dismiss (`a_base_write_after_the_migration_shows_at_once_on_release_one`, `:374`).** Both pins require `newest_reply` and `unread_replies` on a message dismissal (`a8f01faa:api/v2_me.go:972-986`, `planMessageMark`; the same rule at `c7a4dcd6:api/v2_me.go:1243`). Fixed: the row takes S's answer id from the base's reply and dismisses with `newest_reply` and `unread_replies` set to it.
- **"Left the connection open" (`an_answer_that_meets_a_base_process_reaches_release_one`, `:983`).** This is a test defect. The guard's no-route answer does send `Connection: close` (`c7a4dcd6:packages/envoy/internal/dispatch/routes/router.go:1503-1515`, `writeNoRoute`). But net/http's client deletes `Connection: close` from the response header and reports it as `response.Close` (`$GOROOT/src/net/http/transfer.go:767-769`, called at `:510`). So the row's check that the header holds "close" can never pass. Evidence from the guard run guard-1b: only try 0 was flagged, and try 1 went to release 1 on a new connection, so the base did close it. Fixed: the row checks `response.Close`.
- The same header read is in the red-list row `the_base_answers_no_route_at_each_new_path` (`:1262`, `:1267`), which records `answer.header.Get("Connection")` and so would always record `""`. Fixing it needs the harness's `httpAnswer` to carry `response.Close` (`dispatchProcess.send`, not one of my files). I left it unchanged.

**Point (5)(c), found on the way:** the base's 401 BROKER_TOKEN_NOT_A_SESSION comes from the row's token, not from the base's real answer. Both builds refuse a token whose introspection names neither a person nor a service (`a8f01faa:packages/envoy/internal/ciphertoken/brokertoken.go:276-284`; the same at the head, `:276`), and `releaseOneProjectToken` named no person. Fixed: the token names `Person: alice`. This changes no want. The session-token readers I added use the same token.

**Item 2, control patches so far** (`merge2/controls/`): `the_base_search_and_reads_give_no_text_of_a_direct_post.patch` (`model.EventBody` cuts at 1<<30 units, so the event carries the whole body; expected red at the event-log check). Earlier: `vector_pass_keeps_the_windows_the_head_wrote.patch` and `the_carried_history_reads_on_the_head_alone.patch`.

**Item 1, first run: no evidence.** rowsfix-r1-guard (20261224T012741Z-4084d831ce4e-e6f7) applied no patch. Its output shows the old failures at the old line numbers. Cause: run-rows.sh and run-alone.sh staged the patch as `<name>.rows.patch`, while rows-job.sh applied only `$RT_INPUTS/rows.patch`, and its `-s` test skipped the missing file in silence. Main fixed rows-job.sh: it now applies every `*rows.patch`, fails the Job if a patch does not apply, and writes `patches-applied.txt`. The same flaw voided every earlier control run made through run-alone.sh. Rerun in flight: rowsfix-r2-guard, 15 rows. The vector-pass diagnostic is rowsfix-diag-vp2, with its scratch patch at `/legion/scratch/tmp/tmp.5mYwevnV7F/diag-vector-pass-timeline.scratch.patch`: deadline 300 for that one target, and a per-250-ms timeline of X's block state, windows, vectors, active embedder identity and processes, plus the base's embed, block-index, WARN and ERROR lines.

**More fixes since (working copy):**
- Every roll process now logs, on a failed row, its last WARN and ERROR lines and its embed lines (`logOnFailure` in twobuild_release_one_roll_test.go).
- Row (1) is split by phase, because it timed out at 53 s inside the loop that writes the 101 crowd posts:
  - `TestTheBaseFailsAndDoublesNoReleaseOnePostWhileItHoldsThePublisher`: the base holds the publisher, plus the crowd, the undeliverable attempt and the base's later sends.
  - `TestTheBaseDoublesNoReleaseOnePostOnceReleaseOneHoldsThePublisherAndAfterARollback`: release 1 delivers once, then the rollback.
  - Both share `startReleaseOneBaseHolds`. The crowd is now written eight at a time (`releaseOneDirectPosts`). RELEASE_ONE_TWOBUILD lists both parts.
- `a_killed_heads_sends_are_finished_once_after_a_rollback` now seeds its carried shapes without killing a base process (`seedReleaseOneCarried`). `strandReleaseOneCarried` is now that seed plus the strand. Before, the killed base stayed live in the registry for its window, which the row does not test.
- **Diagnosis, `a_base_takes_the_role_holders_answer_to_a_moved_reply_after_a_rollback` (0 answers of H): test defect.** An answer's comment names the post it answers in `answers` and its thread's head in `reply_to` (`store/migrations/20261223091103_messages_mirror.up.sql:5-6`; `20261223091100_mirror_functions.up.sql:379-385`). The row counted `reply_to = reply`. It now counts `answers = reply`.
- **Diagnosis, `a_base_message_retry_of_a_moved_post_is_published_once_under_one_key` (0 publishes): test defect.** Release 1 relays a carried post's comment-kind intent only as the outbox's holder: its intent pass runs under the publisher's hold (`outbox/intents.go`, `intentPasses(ctx, hold *duty.Hold, …)`). The guard keeps the base off such an intent. Row (1) asserts the same: release 1's posts are not sent while the base holds the publisher. This row never handed the publisher to release 1. It now writes `taken` and `resumed` while the base holds the publisher, then stops the base, waits for release 1 to hold the publisher, and starts the base again beside it before release 1's Retry. No want changed.

**Point (5), the base's real answers (no want changed):**
- (a) Carried pending attempt while the base lives. Guard pin: the base's comment Retry of a moved direct post answers 403 THREAD_FORBIDDEN, because `refuseOwnerlessComment` answers 403 on every route whose `{id}` names a comment with no issue and no document, before the route runs (`c7a4dcd6:packages/envoy/internal/dispatch/api/ownerless_comment_guard.go:38-56`, refusal text at `:125`). a8f01faa pin: no such guard. The comment Retry route runs (`a8f01faa:api/comment_delivery.go:557`, `createCommentDelivery`) and opens an attempt, so comment_deliveries changes.
- (b) Attempt of a post deleted on the base. Guard pin: the base's `DELETE /api/v1/comments/{direct}` meets the same guard, so 403 THREAD_FORBIDDEN (`ownerless_comment_guard.go:38-56,125` at c7a4dcd6). a8f01faa pin: `deleteCommentAs` (`api/comment_delete.go:34`) refuses with 400 OWNER_INVALID "owner requires exactly one issue or artifact". That text is written only at `api/anchors.go:95`, `api/asks.go:1242` and `api/comment_queries.go:146` at a8f01faa. So under the guard, the row's premise (the base deletes a direct post at the comment route) cannot hold.
- (c) A base plugin's answer refused on the base. See the token finding above: the 401 came from the row's token, which named no person. With the person named, the guard's comment says a project-scoped credential's write never meets the ownerless refusal; the project check refuses it (`ownerless_comment_guard.go:31-33` at c7a4dcd6). The rerun will show the base's real answer.

**Control patches** (`merge2/controls/`, each passes `git apply --check`):
- `vector_pass_keeps_the_windows_the_head_wrote.patch`
- `the_carried_history_reads_on_the_head_alone.patch`
- `the_base_search_and_reads_give_no_text_of_a_direct_post.patch`
- `a_base_takes_the_role_holders_answer_to_a_moved_reply_after_a_rollback.patch`: the messages mirror writes `answers` null.

Still to write once the rerun shows where each row reaches: the three role-owner rows, kept_role_copys_end, base-noded, dismiss, balancer, plugin, retry, killed-heads, and the two parts of row (1).

## Point (1): the_carried_history_reads_on_the_head_alone (a session read the ownerless role post by id: 200)

**Cause: the row, not the head's read rule.** The post already had an owner when the row read it.

- The row names the role's holder before release 1 starts: `roll.listener.setRole(role, sessions[0])` (`twobuild_release_one_test.go:2258` at 62dda5fc). It holds only the role post's *send* at the stand-in (`:2259`), then starts the head (`:2261`).
- Release 1's relay resolves the holder and records it *before* it sends. `recordCommentIntentResolution` writes the session onto the pending attempt (`packages/envoy/internal/dispatch/api/relay_comment_intent.go:490`, `session_id = coalesce(session_id, $5)`). In the same transaction it makes that session the post's owner (`:506-509`, `moveCarriedOwner` → `mirror_move_owner`). Only after that does it send.
- The head's by-id rule admits the owner (`api/direct_posts.go:325-326`, `if *owner == session`). It refuses an ownerless post (`:322-323`, then 403 THREAD_FORBIDDEN at `:306-309`).
- Evidence: the census tick at `:2281` ran before `hold.Release()` (`:2282`). It found the node's parties `[person:alice session:<S>]`. A carried post gets `session:<owner>` only once it has an owner (`graphstore/objects.go:195-206`). Runs: twobuild-3 (a8f01faa pin) and guard-2b (guard pin), both in jobs-62dda5fc.
- The base pin does the same: its message relay writes the holder at claim renewal, before it sends (`git show a8f01faa6a98:packages/envoy/internal/dispatch/api/relay_message_intent.go:269-271`).

**More defects in the same row, all in the test:**

- The author party is spelled `person:<login>`, not `user:<login>`. `graphstore.KindPerson` is `"person"` at f96c9e00, 749742329e, a8f01faa and 62dda5fc (`graphstore/people.go`, `AuthorOf` at `:79-80`).
- The row's "session" reader is the shared agent bearer with `?session=`, which proves no session. The reference read admits a session only when its credential proves it (`refs/direct_posts.go:18`, `who.Kind == "session" && who.Proven`). So S's read by reference was 404. The plan says "a session token" (plan-latest.md:422).
- The reference read "at a cut" uses `GET /api/v1/references?…&as_of=`. That route has been `AsOf: asOfNoHistory` at f96c9e00, a8f01faa and 62dda5fc (`api/route_api_v1_references+get.go:48`), so it answers 400 AS_OF_NOT_SERVED.

**Not yet shown:** whether the head refuses a session token's read of a *truly* ownerless carried post by prefix and by reference. The first run of the fixed row will show it. Note: `ownerlessCommentOr` (`refs/prefix.go:348-353`) holds an ownerless post only to `access.PartyClause`, which admits an open viewer of a conversation that has a party. So the by-prefix read may turn out to be a production defect.

## Changes in the working copy (not committed by me)

All are in `packages/envoy/cmd/dispatch/`.

1. `twobuild_release_one_index_test.go`: `releaseOneWindows` reads `embeddings.moved` only on the comment side. That column comes from release 1's migration 20261223091022, so the message-side read before the migrations was an SQL error. I also dropped the unused `Parked` field. **Main committed this as 3bea1b5b51.** It fixes the `index_test.go:200` failures in 4 rows.
2. `twobuild_release_one_test.go`:
   - Readers: `releaseOneReader` gains `token`. `releaseOneTokenReader` is a session token: a broker token proving the session (`releaseOneProjectToken`), signed per request path. `releaseOneReadStatuses` uses it.
   - Carried history row:
     - The role post's intent is put in back-off (`next_attempt_at` one hour ahead) before the head starts.
     - The ownerless reads run with S's session token, plus the census tick, wanting `graphstore.PartyPerson(alice)` and `role:R`.
     - Then `releaseOneEndBackOff` clears the back-off and sends the `dispatch_delivery_intents` notice (the notice an intent's insert sends). After that, delivery to S, the owner becomes S, S's token reads, and a census tick wants `person:alice` and `session:S`.
     - The head starts with `releaseOneBrokerEnv`.
     - The stand-in hold is removed.
     - The at-a-cut step now reads the reference's own address at the cut: `GET /api/v1/issues/{key}/messages/{id}?as_of=<cut>` for the cited and the citing post. **This changes the step's mechanism; the architect should confirm it.**
   - `releaseOneRoleMessage` writes the role attempt with `session_id ''`, as the base writes it (`a8f01faa:api/messages.go:477-479`). This fixes the `:1877` and `kept_expiry_test.go:204` NOT NULL failures in 4 rows. It gains `held bool`, which writes the intent in back-off. The new `releaseOneEndBackOff` ends it.
   - The 3 `a_base_written_role_message_takes_its_owner_on_reach_*` rows get the same treatment, because the same race would make their ownerless reads fail:
     - the intent starts in back-off;
     - H reads with a session token, and the head starts with the broker env;
     - the author party is spelled `person:alice`;
     - the hold is removed.
   - `a_base_noded_direct_post_resolves_…`: session-token readers for s and other, the head with the broker env, and `person:alice`. Its real failure, the base's census never writing the node within about 20 s, is **not fixed**. The base's tick writes a node only for a comment with `node_kind is null` (`a8f01faa:docs/block_index_roll.go:40-44`). That needs a run to diagnose.
   - Block cap row: the long body is now 3 paragraphs of 14,000 units (more than 42,000 in all), each within the per-block cap. **Point (2):** the cap is per block, not per body: `contracts.DispatchBlockUnits` = 32000 per block (`itemblocks/bounds.go:55`) and `DispatchItemBlocks` = 32768 blocks, the same at a8f01faa. So a body over 32,000 units can still be stored, and the event-log step (`DispatchEventBodyMax` 32000, cut by `model.EventBody`, `model/model.go:4210`) can still fail. The step stays.
3. `twobuild_release_one_kept_expiry_test.go`: the call passes `held=false`.
4. The frames fixture is unchanged. I ran its writer, and then put the file back byte for byte (see point 3).

## Control patches (/legion/scratch/tmp/impl/merge2/controls/)

`git apply --check` passes on the workspace for both.

- `vector_pass_keeps_the_windows_the_head_wrote.patch`: removes the cross-side window delete in `20261223091135_embedding_window_states_mirror.up.sql`. Expected red: `:2573` (W1 kept), or `:2569` if the copy runs first.
- `the_carried_history_reads_on_the_head_alone.patch`: `graphcensus/comment_pass.go:160` writes no restated nodes. This is the plan's kept control: "skipping the rewrite of the node's parties at the owner change". Expected red: the parties check after S owns the post.

Controls still to write: the 3 role-owner rows, kept_role_copys_end, block cap (break the event body cut in `model.EventBody`), and base-noded.

## Point (3): frames fixture

- The fixture is `packages/envoy/cmd/listener/testdata/release_one_direct_post_frames.json`, not packages/contracts/fixtures.
- I ran its writer through the slot: `slot.sh env GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL=… go -C packages/envoy test -count=1 -run '^TestReleaseOneWritesNoMessage$' ./internal/dispatch/api -args -update`. Output: `ok … 6.521s`. Only ids and times changed. The direct-post frames already carry `proven: true`. The carried direct and role frames lack it, so I put the file back.
- **Cause of the row's failure:** the writer seeds carried posts by SQL with storetest's actor `{"kind":"user","id":"alice"}`, which has no `proven` (`internal/dispatch/store/storetest/message_shapes.go:308-315`). The row writes its carried post through the base pin's API, which stores `proven: true`. Fixing that needs a storetest change (outside my paths), then the writer run again.
- Not yet done: checking the guard's edge listener rule on `actor.proven` at c7a4dcd6, which is not in the local clone.

## Point (5): facts not gathered yet

The three rows: carried attempt while the base lives, deleted-on-the-base, and plugin answer. Their earlier answers are in rows-classification.md. I read no base file:line for them yet.

## What remains (in order)

1. One run-rows.sh run of the rows changed here, to see each reach its own assertion: the 4 index rows, carried history, the 3 role-owner rows, kept_role_copys_end, base-noded, block cap. Then write the missing control patches.
2. Test defects found but not fixed:
   - `a_base_write_after_the_migration_shows_at_once_on_release_one`: the base's dismiss now needs `newest_reply` and `unread_replies` (`:374`).
   - `an_answer_that_meets_a_base_process_reaches_release_one`: under the guard pin, try 0's no-route answer leaves the connection open (`:983`).
3. Waits and splits (point 4): `the_base_fails_and_doubles…` and `a_killed_heads_sends…` (both past 53 s), and the wait rows. Rows that wait for release 1 after the base stops wait on Main's intents.go fix.
4. Diagnoses: `a_base_takes_the_role_holders_answer…` (0 answers of H), and `a_base_message_retry…` (0 publishes).
5. Point (5) facts, and the guard edge rule for point (3).

## Checks run

- `gofmt -l` on the three changed files: clean.
- No Bazel. No run-rows.sh run since the edits. The changed rows have not been compiled: `cmd/dispatch` cannot be compiled in the pod.
