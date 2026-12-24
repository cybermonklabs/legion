# TwoBuildRowsFix2 report (continuing TwoBuildRowsFix)

**Status: in progress (continued).** Batch 2 (the m6-tested files) is committed by Main as 735cb5ed40. In the working copy since then, not yet run:
- **The move**, per Main: the five long rows in `twobuild_release_one_moved_test.go` (tag `twobuild`); roll_test and ownerless_test untagged; the 12 helpers moved into roll_test; the five dropped from RELEASE_ONE_TWOBUILD; `DISPATCH_RELEASE_ONE_BASE_BUILD` declared on dispatch_twobuild_same_test and dispatch_twobuild_previous_test; and previous_test's `args = ["-test.skip=^(…the five…)$$"]` with a comment saying why. Bazel needs the `$` doubled, as `$$`; rowsfix2-t2-previous failed analysis on a single `$`.
- **Killed heads**: the retry goes to a carried broadcast copy addressed to another session, not to the carried attempt's session.
- **Bound**: release 1's untried intent is also aged past `contracts.DeliveryDuplicateWindow`, since `model.Bound` gives a never-tried intent that window. `releaseOneBound` is removed.
- **Diagnostics**: drained by both logs each post's refs right after the writes; vector pass holds each owner key reports any delete that answers before the batch holds it.

**m9 (launched after Main lifted the pause, 73716c98 plus every path of mine through `run-rows7.sh`):**
- **Jobs:**
  - `rowsfix2-m9-base4`: all35, plus postmirror_test, formal_model_post_mirror, and store_test shards 29, 26 and 12 (the trigger test, TestEveryWriteToAMovedPostReachesTheOtherSide, TestEachMessageShapeIsCarriedIntoItsComment);
  - `rowsfix2-m9-guard4`: guard22;
  - `rowsfix2-c9-nofix` (`NOFIX=1`, the mirror fix left out): row 34 and store shard 29, both expected red;
  - `rowsfix2-c9-keptrole`: the kept-role control;
  - `rowsfix2-bom-73716c98` and `rowsfix2-bom-cf33fc9a`: the BOM test alone, through run-alone.sh;
  - `rowsfix2-m9-carried-guard4`: carried history with its new step.
- **Checks before launch:** gofmt clean on every changed Go file. The leak check exits 0 on every line added since 73716c98.
- **Added since the last report** (all included in the m9 patch):
  - **moved_posts_mirror_triggers_test.go** (Main gave me the file): the comment-side queue triggers get a `direct` fire, a comment of no issue and no document, run after `directSeed`. Under the guard it must owe on the comment side alone (`mirrorOwedSides` reads `comment`). The issue-post fire still asserts it owes nothing. The `sortedOwed` text and the test's text now state the exception and why.
  - **Carried-history direct-post step: written, then dropped** (architect 1442c138). TestADirectPostCountsTowardNoReferencedByCount, BacklinkCountsFix's in-process test, now carries that proof. The row is back to its earlier text plus the vector wait. The m9 base and guard snapshots (12:30 and 12:32) were taken before the step went in. The `rowsfix2-m9-carried-guard4` run never started: `jj diff` refused with "working copy stale". `rowsfix2-c9-keptrole` hit the same refusal and was relaunched after Main's update.
- **Collecting m9 if my session's runners die with the turn.** The remote Jobs go on. For each name `<n>`, `/legion/scratch/tmp/impl/merge2/jobs-rows/<n>.runner` (or `jobs-alone/` for the BOM runs) holds the `gs://<build-bucket>/out/legion/<run>/pod.log` URI. Copy `artifacts.tar.gz` beside it and read `out/labels/build-status.txt`, `attempts.tsv` and `bazel.log`, as the runner scripts' tails do (`bash /legion/scratch/tmp/impl/merge2/collect-alone.sh <n>` for the alone runs).

- **same_test whole, from the workspace move** (rowsfix2-t5-same = 20261224T110123Z-73716c980e11-e87c): PASSED in 1027.1 s. The five moved rows each `--- PASS`: 56.6, 74.9, 99.7, 107.8, 235.0 s.
- **previous_test whole, the five skipped** (rowsfix2-t5-previous = 20261224T105251Z-73716c980e11-905b): PASSED in 1571.2 s, still over 1350 s with none of my rows. The BOM test took 967.95 s, timed from its CONT at 11:44:02, about 10 min in (4-CPU Job, so `-test.parallel` 4). After its templates it waits in `dispatchSlots.reserve(t, 2)` (twobuild_item_blocks_test.go:419, process_slots_test.go:186) and logs nothing more, so slot wait and work can't be split yet. Told Main.
- **m8 guard** (20261224T105829Z-73716c980e11-eb4e): 18 of 22 pass. Bound passes (34.9 s) and killed heads passes (60.0 s, must move). Red: carried history (a race on the window's vector), kept role, drained by both (the base's direct message never gets refs written), index debt (a race on Z2's claim).
- **m8 base** (20261224T105553Z-73716c980e11-11fd): 20 of 35 pass, including vector pass holds each owner key (21.3 s) and bound (31.5 s). Index debt fails at "Z's vector did not carry back to its parked row".
- **Since m8, not run:**
  - carried history waits for the window's vector;
  - index debt waits for the base's own Z2 claim time and prints both of Z's rows on failure;
  - kept role is judged by its cursor (Main: no weakening if the lock is the pass's own and its control stops the cursor);
  - drained by both also logs the comment-side queue rows.
- **Kept-role control:** `controls/a_kept_role_copys_end_is_settled_by_release_one.patch` (applies at 73716c98) adds a trigger to `20261223091100_mirror_functions.up.sql`. On a later attempt of a carried issue post, it appends a comment.created event naming the post, so the guard's base reads the post as its own, takes the issue lock (c7a4dcd6 outbox/role_expiry_notices.go:450, events/broker.go:52-65) and the cursor stops. Combined with the scratch deadline in `kept-role-control-measure.patch`; label file `kept-role.txt`.
- **When the pause lifts (m9):**
  - `CONTROL=…/measure-deadline.patch run-rows6.sh rowsfix2-m9-base4 all35.txt`;
  - the same with `guard22.txt guard`;
  - `CONTROL=…/kept-role-control-measure.patch run-rows6.sh rowsfix2-c9-keptrole kept-role.txt guard`.
  Then send m9 as the batch: files plus runs, gofmt and leak check first.
- **Drained by both: a production gap, reported to Main.**
  - Main queues references only for an issue message (baseline.up.sql:14266, 14280, 14287, `WHEN new.issue_key IS NOT NULL`).
  - Release 1's mirror writes the comment twin under the mirroring guard (mirror_functions.up.sql:379; messages_mirror.up.sql:29-33). Under the guard, the comment triggers owe nothing (owed_records_mirroring_guard.up.sql:3-12, 60-80).
  - `mirror_owed` skips a post with no issue (mirror_functions.up.sql:1258-1266).
  - So a direct message the base writes owes no comment-side reference queue, and never gets refs (m8: refs `[]` right after the writes and after each drain).
- **BOM regression** (Main: cf33fc9a's 147 s was on the same 4-CPU shape):
  - Timeline log lines added to twobuild_item_blocks_test.go (Main handed me the file): slots reserved, both builds started, items written, each item indexed, each twin's texts drained, reads compared.
  - Patches: `bom-log.patch` (the log lines alone; the file is unchanged from cf33fc9a to 73716c98) and `bom-full.patch` (my paths from 73716c98).
  - When the pause lifts:
    - `BAZEL_ARGS='--test_arg=-test.run=^TestTwoBuildsWriteTheSameBlockRowsForABodyThatStartsWithAByteOrderMark$' run-alone.sh <ref> rowsfix2-bom-<ref> previous-label.txt <patch>`, at 73716c98 with bom-full.patch and at cf33fc9a with bom-log.patch.
    - If it is slow alone at 73716c98, bisect alone at e8d0705b, then 28524f8b.
    - `--test_filter` does not reach the inner binary: the wrapper passes its own `-test.run` (bazel/go/wrapper.sh:36), and the last `-test.run` wins.
- **Mirror fix, written, not run (Main put it in my scope).**
  - Migration `20261223091101_owed_records_mirroring_guard.up.sql`: under the guard, `block_grammar_owe`, `refs_forms_owe` and `refs_grammar_owe` still owe a comment of no issue and no document. So do `refs_decisions_forms_owe_inserted_comment_block_refs`, `refs_forms_owe_deleted_comment_block_refs` and the three `*_relay` functions, for such a comment. The header says why. The .down.sql is unchanged.
  - Model `post_mirror.qnt`:
    - new `owesUnpaired`;
    - `toComment` owes p2's comment when its row changes, the carry included;
    - `copyEnd` likewise;
    - `commit` resets `indexed` when the comment side newly owes;
    - new run test `aBaseEditOfADirectPostOwesItsCommentTest`.
    
    No property's text changed. README lines 30 and 34 now name the owe. The five fault patches are rebased (one-direction's context; the others' line numbers), and all five pass `git apply --check`.
  - The copy: its `comments` and `comments_without_root*` steps now owe a historical direct post's comment-side queues. They are upserts of one row per (kind, id), and `owedQueueSteps` and its `_dropped` step touch issue posts only. So there is no double write, but release 1's drains will index the references of every historical direct post after the roll.
  - Not covered at the store level: `TestEveryTriggerOnAMirroredTableIsSorted` fires only issue posts. Its `sortedOwed` text ("owes nothing under it") no longer holds for a direct comment, and no store test fires a direct comment under the guard.
- **Where I stopped (request budget).** Main's pause is still on. Nothing has been launched or compiled since. Remaining, in order, once the pause lifts:
  1. gofmt `twobuild_item_blocks_test.go` and the release-one files. Run the leak check on the lines added since 735cb5ed.
  2. m9:
     - all35 at the base pin and guard22 at the guard pin (measure-deadline.patch);
     - the kept-role control (`kept-role-control-measure.patch`, guard);
     - row 34's control: this fix reverted, expected red at the queue assertion. Patch not yet written: make it as the reverse diff of the migration file from 73716c98;
     - `//packages/envoy/internal/dispatch/store/postmirror:postmirror_test`, `:formal_model_post_mirror` and its `formal_model_post_mirror_*` targets;
     - the store shards that hold TestEveryWriteToAMovedPostReachesTheOtherSide and TestEachMessageShapeIsCarriedIntoItsComment, placed with `GOTAGS=race python3 /legion/scratch/tmp/tmp.8EqN3TMIIu/shards.py`.
     
     run-rows6.sh snapshots only the release-one paths: the migration, the model, the faults, the README and twobuild_item_blocks_test.go need adding to its patch, or a run-target-style extra patch.
  3. BOM alone: at 73716c98 with bom-full.patch and at cf33fc9a with bom-log.patch. Bisect e8d0705b, then 28524f8b, if it is slow alone at 73716c98.
  4. Send m9 as the batch. Its files: the release-one rows, BUILD.bazel, twobuild_item_blocks_test.go, the migration, post_mirror.qnt, README.md, faults/*.patch.
  5. Still red or over budget:
     - index debt (the Z rows are logged on failure now);
     - carried history (waits for the vector now);
     - base_writes_between_the_triggers_and_the_copy_are_equal_after_it: 35.4, 42.4 and 56.3 s test time across m3, m8 and m6 (47.8 s attempt in m8), so over 45 s under load.

- `CONTROL=/legion/scratch/tmp/tmp.zUgUsSXEL2/measure-deadline.patch bash /legion/scratch/tmp/tmp.zUgUsSXEL2/run-rows6.sh <name> /legion/scratch/tmp/tmp.zUgUsSXEL2/all35.txt`, and the same with `guard22.txt guard` for the guard pin;
- `bash /legion/scratch/tmp/tmp.zUgUsSXEL2/run-rows6.sh <name> /legion/scratch/tmp/tmp.zUgUsSXEL2/same.txt` (or `previous.txt`), no CONTROL, for a whole target from the workspace (the move is in it now).
Then: send Main the next batch, made of the move, the two fixes and the two diagnostics, once those runs pass, with gofmt and the leak check; report previous_test's whole time and the BOM test's time without the moved rows; then the remaining red rows (index debt "Z's vector did not carry back", kept role's lock queue, drained by both, vector pass holds each owner key at the base pin).

**Reworked controls at 6fc5216b:**
- Role holder's answer (20261224T093027Z-6fc5216be44d-1c63, patches applied: 1): red at `:1875`, "H's answer on the base: 404 MESSAGE_NOT_FOUND … want 201". That is the row's claim, so it counts.
- Head answer (20261224T100528Z-6fc5216be44d-a188, patches applied: 1): red, but at setup. At `:1829` the run gave up waiting for the migrate step to exit (`dispatch migrate`), so the patched mirror function stalls the migration before the row starts. Rework the control so the migration finishes and the row fails at the base's read of the thread (`:1857`).
Was running when stopped:
- `rowsfix2-m7-base4` (35 rows, base pin) and `rowsfix2-m7-guard4` (22 rows, guard pin): all of the above, with the scratch deadline.
- `rowsfix2-t4-same`: same_test whole, from the workspace.
- `rowsfix2-t3-previous`: previous_test whole without the five rows (batch-2 files plus `move2.rows.patch`, the same move).
- The two reworked batch-1 controls at 6fc5216b.

**In-target numbers** (t1, both targets with all five): same_test 1103.7 s whole (20261224T085740Z-616711c4125f-8738); previous_test 1762.2 s whole (20261224T085740Z-616711c4125f-a6f2). In previous_test the BOM test (`TestTwoBuildsWriteTheSameBlockRowsForABodyThatStartsWithAByteOrderMark`, twobuild_item_blocks_test.go:415) took 1031.97 s. Its own lines appear only from about 09:47 (CONT, then its templates), so most of that is time paused behind the target's parallel limit (4 CPUs). The t3 run will show whether it stays slow without the moved rows.

**Batch-1 controls:** red for their own reason: owner check, role message from the base, frames, write after the migration, part B, relays once (its wait is its claim), keyword fill (likewise), parked window (`:3137`, "message-side windows … differ from their twins in vector", run 20261224T…, patches applied: 1). The reworked role holder's answer and head answer are running.

**Keyword-fill control, under Main's ruling: counts.** The row's claim (doc, `:2653-2655`) is that once a release-1 process holds the fill, every version from the base's cursor is written and the direct post has none. The wait that timed out (`:2685`, "release 1's keyword fill to write every version from the base's cursor") is that claim. The control makes release 1's fill version the ownerless post (`textversions/rules.go:361`), so the fill cannot pass it.

**Drained by both, a lead, not proven.** Release 1's orphan sweep counts a `from_kind = 'message'` ref as an orphan unless its comment has an issue (`refs/rebuild.go:121,140`). So a direct post's message-side refs are deleted by it. The refs mirror (`20261223091124_refs_mirror.up.sql:31-44`, `mirror_functions.up.sql:1100-1107`) then deletes the paired comment-side ref, which would leave the base's direct message with no refs of any kind, as m3 shows. The captured block-index lines read `orphans_gone=0`, but they are only each process's last lines. A log of each post's refs right after the writes is held out of the batch (edit register `drainedRefsLog`) until Main commits the m6-tested files.

## Where I stopped (continue here)

1. **Runs that die with this turn** (as the last turn's runs did; relaunch each):
   - `rowsfix2-m4-guard4`: the 27 rows, guard pin, edits up to 08:06.
   - `rowsfix2-m5-base4`: all rows, base pin, with the killed-heads fix.
   - Batch 1's control lanes: relays once, keyword fill and parked window.
   Relaunch from the workspace (cwd matters):
   - `CONTROL=/legion/scratch/tmp/tmp.zUgUsSXEL2/measure-deadline.patch bash /legion/scratch/tmp/tmp.zUgUsSXEL2/run-rows6.sh <name> /legion/scratch/tmp/tmp.zUgUsSXEL2/all.txt` (add `guard` and `failing27.txt` for the guard pin);
   - `SKIP_GREEN=1 bash /legion/scratch/tmp/tmp.zUgUsSXEL2/alone-batch1.sh 6fc5216be44d137cae66d941b4431ef2a34c1e3c <rows>` for the controls.
   Keep the turn alive until they end. A finished turn kills them.
2. **Unrun edits since m3** (each must pass in the next run before Main commits it):
   - killed-heads stand-in fix and id log (harness, row);
   - meaning queries (vector pass keeps, row 30) and the carried-history logging;
   - row 31: fixture of six spread posts and the more-than-one-batch check, `releaseOneCopyOneBatch` requiring the cursor to move short of the last window, the per-window cursor allowance, the scan check, C's pending text at most once;
   - bound row: the base's intent written 72 h + 1 h back, and the wait's last value;
   - kept-role diagnostics;
   - drained-by-both diagnostic;
   - the no-route `releaseOneCallClosing`, the fixture log, and the new `packages/contracts/fixtures/no_route_answers.json`.
   Then gofmt and the leak check on the lines added since 6fc5216b. Both were clean at 07:58, before the last edits.
3. **Controls to run**, at the guard pin where marked:
   - part A / 2c (guard);
   - the deleted-post row's moved-post leg and `--direct` leg (guard);
   - the carried row while the base lives (guard);
   - row 31 (a) and (b);
   - row 30;
   - keyed write;
   - the two reworked batch-1 controls (role holder's answer, head answer).
   Not controllable from release 1 (for the architect): the deleted-post row's mention leg, settled by the guard base's own delete (`c7a4dcd6:api/comment_delete.go:264-283`); the carried issue message's 404 leg, until m4 shows which base path answers it.
4. **Main's order**:
   - killed heads: cause found (test defect), fix unrun;
   - duty_passes step: the still-red rows that wait on index passes already clear duty_passes under the conditions (rows 28-31, drained by both, carried history, vector pass). Kept role copy's end fails on a lock queue, not a pass wait. The bound row waits on release 1, not the base;
   - in-target numbers: started.
5. **In-target move, started but not edited.** The five moved rows need 12 helpers from twobuild_release_one_test.go: `awaitReleaseOneClaimsLapsed releaseOneCarried releaseOneLapseClaims releaseOneOnTime releaseOneSendsSince requireReleaseOneDeliveredOnce requireReleaseOneKeysOnce requireReleaseOneRetryOnce seedReleaseOneCarried seedReleaseOnePosts strandReleaseOneCarried testCarriedPendingAttemptIsSentOnceUnderItsMessageKey`. They also need all of roll_test. Nothing else in a tagged file: checked with the AST tool `/legion/scratch/tmp/tmp.zUgUsSXEL2/deps`. Plan:
   - untag roll_test, as the harness already is;
   - move the 12 helpers into it;
   - put the five rows in `twobuild_release_one_moved_test.go` with `//go:build twobuild`;
   - drop them from RELEASE_ONE_TWOBUILD;
   - add `DISPATCH_RELEASE_ONE_BASE_BUILD -> //packages/envoy/scripts:dispatch_release_one_base_release` to both same_test and previous_test builds, so both run all five for the measurement;
   - measure both targets whole and send Main each row's `--- PASS` line and each target's whole time.
   The name-clash check came back clean: no declaration in roll_test, and none of the 12 helpers, shares a name with another `_test.go` file in the package. The final split is measured only at a base pin holding INFRA-9881's merge (envoy 0f6e6d13).
6. **Keyword-fill control** (`the_keyword_fill_pauses_at_a_direct_post_on_the_base.patch`, 20261224T074703Z-6fc5216be44d-277d, patches applied: 1): red, but at a wait. It failed at 45.2 s at `:2597`, "gave up waiting for release 1's keyword fill to write every version from the base's cursor … last read: 23". This is the case the patch's note foresaw: release 1's fill stalls on a version it cannot write for an ownerless post, rather than failing at the version count. It needs a rework that keeps the fill running, or a ruling that a stall counts. The parked-window control run died before collection; relaunch it.
7. **Relays-once control** (`the_base_relays_a_release_one_reply_in_a_moved_issue_thread_once.patch`, release 1 queues no mention intent; 20261224T075325Z-6fc5216be44d-7670, patches applied: 1): red at 45.7 s at `:536`, "gave up waiting for release 1's reply, the base holding the publisher: the listener to store one send". That wait is the row's own claim, that the base relays release 1's reply once, so the row is red for the reason it names, though it shows as a timeout.

## m3 (4 CPUs, scratch deadline 240 s, 616711c4 plus my files at 06:58)

Runs: `rowsfix2-m3-base4` = 20261224T065858Z-616711c4125f-d784 (base pin a8f01faa), `rowsfix2-m3-guard4` = 20261224T065825Z-616711c4125f-aad9 (guard pin c7a4dcd6, `-update`).

- **Passing under 45 s, base pin:**
  - owner check 11.2 s
  - role message from the base 13.9 s
  - role message after the base stops 17.6 s
  - role message from a kept attempt 17.9 s
  - relays once 18.1 s
  - frames 18.2 s
  - base-noded 18.4 s
  - parked window 18.5 s
  - write after the migration 20.4 s
  - head answer 24.6 s
  - takes the role holder's answer 24.9 s
  - keyword fill 25.3 s
  - part B 29.9 s
  - base settle 35.2 s
  - base writes between the triggers 36.1 s
  - message retry 43.5 s (55.0 s guard)
- **Passing under 45 s, guard pin:**
  - plugin's answer 19.4 s
  - answer meets a base 23.5 s
  - plugin holder's answer 27.7 s
  - base search and reads 29.7 s
  - 2c 34.5 s
  - keyed write 34.5 s
  - deleted-post row 39.7 s (architect's decision)
  - carried while the base lives 40.4 s (architect's decision)
  - part A 44.9 s
- **Passing over 45 s** (the must-move list sent to Main), base / guard:
  - reply after a rollback 89.4 / 102.4 s
  - 48 h 78.4 / 86.0 s
  - holds until the base ends 66.8 / 87.6 s
  - carried after the base stops 51.0 / 69.4 s
  - message retry 43.5 / 55.0 s
- **Red, with causes:**
  - **Killed heads** (148 s): a test defect in the stand-in, fixed in the working copy. `awaitArrival` (harness :240-253) threw away each send it did not wait for, and the row waits for three posts in turn (:731-735). Release 1 sends the lapsed carried attempt on taking the publisher, before the direct post is written, so the first wait dropped it and the third timed out (:732, 57bc3855). The stand-in now keeps every arrival on a record. The row logs its three ids.
  - **No-route and direct-reply fixture**: the file did not exist, so the run's writes failed. The two halves each row logged under the guard pin are now `packages/contracts/fixtures/no_route_answers.json`: 30 base rows, 5 head rows, assembled from the logged JSON.
  - **Vector pass keeps windows, index debt, carried history**: no meaning hit, so no `block_id`. The fixture embeds hashed words (`embed/dev.go`), and search's meaning floor is 0.25 (`api/search.go:56`); "newwindow1 newwindow1x" against W2's two-paragraph window comes to about 0.24. The queries now share enough words with the window, and only the target block holds every word of the query. The carried-history check logs the answer and the windows.
  - **Each window**: the scan check counted parked rows whose vector the mirror carried back from their twin (`next=9999…`, `twin=true`). It now leaves those out. C's pending text was embedded once, through its comment twin. The plan's words are that C's carried pending *message* rows stay parked, so the check now fails only past one call. **For Main: that is a looser check than `calls != 0`, made to match plan v279's row 31 text.**
  - **Drained by both**: the moved post (a base direct message written after the migrations) holds no refs of any kind after either build's drain, while release 1's reply holds refs. Not diagnosed further.
  - **Kept role copy's end**: at both pins a base backend queues behind the test's owner lock before the expiry pass moves its cursor. The failure now names the queued statements and counts the carried post's comment.created events, to tell whether the guard reads the carried issue message as its own.
  - **Bound**: release 1 never settled its intent past the bound once the base stopped. The wait now reports the attempts and the intent row.
  - **Vector pass holds each owner key** (204.8 s, base pin): stuck. Not read yet.
- **Batch-1 controls at 6fc5216b:**
  - red for their reason: owner check, role message from the base (`:2056` parties), frames (`:1781/:1791` delivery line), write after the migration (`:453` dismissal), part B (`:329` reads failed);
  - head answer: red at an earlier step (`:1831` 500) — reworked so the mirror carries an answer with no parent;
  - takes the role holder's answer: stayed green under its control (26.3 s) — reworked so the mirror gives a reply with one role mention no message target;
  - relays once, keyword fill, parked window: still running.

## Since the last report (working copy, not run until m2)

- **Deleted-post row** (architect, envoy f4b71841). The post the base deletes at the comment route is now an issue comment of release 1 that mentions S. Its attempt is pending at the delete, because the listener turns the base's sends away until the deletes, and the base relays that attempt as one of its own. The moved post is still deleted at the message route. The base's delete of the direct post must answer 403 THREAD_FORBIDDEN and leave the post's rows unchanged (`releaseOnePostRows`, new in roll_test). Release 1 then sends the direct post once. Controls:
  - `a_release_one_attempt_of_a_post_deleted_on_the_base_is_settled_failed_unsent.patch` (moved-post leg): release 1's comment relay loses its deleted-post refusal (`api/relay_comment_intent.go:169-170`).
  - `…--direct.patch` (direct leg): release 1 writes the direct post on an issue (`api/comment_create.go:1058`), so the guard's base deletes it.
  - Mention leg: no release-1 control. The settle is the guard base's delete (`c7a4dcd6:api/comment_delete.go:264-283`, `api/post_history.go:376-380`). It settles every pending attempt not `LaterReleaseCommentAttemptSQL`, and an issue comment is never that. Release 1 adds no property the base reads there beyond the comment's issue, so it cannot drop one. This one is for the architect.
- **Carried row, while the base lives** (architect, envoy f4b71841). Two legs:
  - the base tab's comment Retry of the carried direct post must answer 403 THREAD_FORBIDDEN;
  - the same Retry of a carried issue message (`ShapeIssueMessage`) must answer 404.
  Neither may change the post's rows. The whole-database digest, which also saw background writes, is gone. Control: `a_carried_pending_attempt_is_sent_once_under_its_message_key_while_the_base_lives.patch`, where the comments copy (`store/migrations/20261223091200_comments_copy.up.sql:73-75` at 616711c4) writes a carried direct message on an issue with no session, so the guard's base does not refuse it. The working copy replaces that migration (the copy-pass rewrite), so this patch must be rewritten once that lands. The 404 leg's control waits until m2 shows which base path answers 404.
- **Bound (row 26)**: cause found. At c7a4dcd6 an untried intent's bound is its send window (`model.RetryDeadline`, `c7a4dcd6:model/delivery_intent.go:94-111`; `IntentSendWindow` = `contracts.DeliveryDuplicateWindow`, 72 h), not 24 h. So the guard's base sent its own 25-hour-old untried intent, as its rule says. The row now writes the base's intent 72 h + 1 h back, which is past either build's bound. No want changed.
- **Drained by both**: the failure now names which post (moved or reply) holds no comment ref and lists its refs of every kind. Refs do mirror between the kinds (`20261223091124_refs_mirror.up.sql`).
- **Row 31** (plan v278, envoy 07706c6a):
  - The allowance (`releaseOneUncopiedWindow`, roll_test, the one home rows 30 and 31 share) now compares the window's own id with `embeddings_copy.cursor`, with the copy not ended. The copy lists by `m.id` and its cursor is the last window it copied, so it can stand inside a post.
  - Before phase two's writes, with both leases held, the row runs one `docs.CopyMovedEmbeddingsBatch` from the test (`releaseOneCopyOneBatch`, new). Three more embedded moved posts (the spread posts) carry the fixture past one batch of 3, so phase two's write-step checks read the cursor among the posts.
  - Controls, each meant to fail at a pair check: (a) `each_window_of_a_moved_post_is_embedded_once.patch`, the parking trigger dropped with the allowance in place; (b) `…--copy-skips-twins.patch`, the batch moves the cursor without `insertMovedTwins`, so phase two's first write-step check fails.
  - The scan check counted every message-kind row embedded in the last 10 minutes, which takes in the windows the base embedded before the migrations. It now counts rows embedded after the migrations, and on failure lists each row's `next_attempt_at`, model and whether its vector equals its comment twin's. That tells a scan's write from the mirror carrying a vector back to a parked row.
  - The Migrate call site is unchanged (Main's coming patch).
- Every control patch in `merge2/controls/` that is mine applies to 616711c4's tree (checked with a temporary index; `/legion/scratch/tmp/tmp.zUgUsSXEL2/mkcontrol-at.sh`).
- The owner-check control is red for its reason: run 20261224T055139Z-6fc5216be44d-1a56, FAILED 31.5 s at `twobuild_release_one_test.go:2084` "an unmarked comment with no owner was stored: the owner check took it", patches applied: 1.
- Leak check on the lines added since 6fc5216b: exit 0.

## Where I stopped (work list, in order)

1. Collect the runs in flight:
   - `rowsfix2-r4-base` (8 CPUs, all rows, base pin);
   - `rowsfix2-m1-base4` and `rowsfix2-m1-guard4` (4 CPUs, 240 s scratch deadline, true times);
   - batch 1's 10 control runs (`rowsfix2-control-6fc5216b-<row>`): each must fail for the reason its row names.
   Read each with `bash /legion/scratch/tmp/impl/merge2/collect-alone.sh <name>` (alone runs), or `merge2/jobs-rows/<name>.art/out/labels/attempts.tsv` (row runs).
2. From m1's times, send Main the must-move list (every row over 45 s at 4 CPUs, with its time). Move no row before Main answers. Candidates so far: base writes between the triggers and the copy, base settle, part A, row 2c, base_alone_embeds_a_parked_window (decision 3), and the wait rows listed under r3 below.
3. Run part A's and row 2c's control (same patch, guard pin) once each row is green alone.
4. Working-copy edits since 6fc5216b, all uncommitted:
   - row 30 rewritten (decision 75983107);
   - vector pass, owner keys: the migrate step now runs before the batch;
   - rows 13 and 35 (decision 2);
   - the forget calls;
   - the narrow allowance in rows 30 and 31;
   - row 25's notice, row 22's wait, and the failure logs.
   m1 runs all of them at 616711c4. Each must pass there before Main commits it.
5. Still to diagnose:
   - drained by both: no `refs` row from_kind 'comment'. The r3 read was cut off by the budget; next, read its lines in `rowsfix2-r3-guard.art`;
   - the bound (`:911`);
   - each window (`:3050`);
   - vector pass keeps windows (`block_id` nil; the r4 logs will show the search answer).
6. With the architect, no want changed:
   - deleted on the base: at the guard pin the base answers 403 THREAD_FORBIDDEN to any comment route of a direct post (`c7a4dcd6:api/ownerless_comment_guard.go:38-56`), so the row's premise, that the base deletes a direct post at the comment route, cannot hold. At a8f01faa it answers 400 OWNER_INVALID;
   - carried pending while the base lives: 403, want 404;
   - the no_route and direct-reply fixtures, which need a `-update` run at the guard pin.

## Batch 1 alone at 6fc5216b, 4 CPUs (rowsfix2-b1-green-6fc5216b = 20261224T051727Z-6fc5216be44d-f09f, no patch, base pin a8f01faa)

| Row | Status | Attempt |
| --- | --- | --- |
| the_owner_check_refuses_an_unmarked_comment_with_no_owner | PASSED | 12.7 s |
| a_base_written_role_message_takes_its_owner_on_reach_from_the_base | PASSED | 14.9 s |
| the_base_relays_a_release_one_reply_in_a_moved_issue_thread_once | PASSED | 20.0 s |
| the_heads_direct_post_frames_are_the_fixtures | PASSED | 20.1 s |
| the_base_alone_embeds_a_parked_window_through_its_twin | PASSED | 20.9 s |
| a_base_write_after_the_migration_shows_at_once_on_release_one | PASSED | 21.4 s |
| a_base_takes_the_role_holders_answer_to_a_moved_reply_after_a_rollback | PASSED | 26.5 s |
| the_keyword_fill_pauses_at_a_direct_post_on_the_base | PASSED | 26.7 s |
| a_head_answer_to_a_carried_attempt_shows_on_the_base | PASSED | 26.8 s |
| the_base_doubles_no_release_one_post_once_release_one_holds_the_publisher_and_after_a_rollback (part B) | PASSED | 33.1 s |
| the_vector_pass_holds_each_owner_key_until_it_commits | FAILED | 45.8 s |
| the_base_writes_between_the_triggers_and_the_copy_are_equal_after_it | FAILED (out of time) | 46.6 s |
| a_base_settle_settles_the_comment | FAILED (out of time) | 46.1 s |

- Vector pass, owner keys: `startHead` ran release 1's migrate step (`twobuild_release_one_test.go:2686` at 6fc5216b: `dispatch migrate exit -1`) while the test held the batch's transaction open. Since e8d0705b the migrate step drains the copied posts' texts under their owner locks, and the batch holds those locks, so the step waited until it was killed. This passed in r2 because fafa7678 had no drain. In production the migrate step always runs before any release-1 process, so before the vector pass. Fix in the working copy: the row runs `roll.migrateLane` (the release-1 binary's migrate step) where it ran the in-process migrations, before it opens any transaction.
- Base writes and base settle: these ran out of time at 4 CPUs. The template phases alone (base migration and first boot, seed, shutdown) took 19.5 s and 26.1 s. Base writes gave up waiting for the base to take the publisher; base settle gave up waiting for a base to exit after SIGTERM. Both passed at 8 CPUs in r2 (38.3 s, 37.2 s). They are must-move candidates until the measure runs below give their true times.

## In flight

- `rowsfix2-r4-base`: all 40 rows at the a8f01faa pin, 8 CPUs, through `run-rows5.sh` (e8d0705b plus the working copy as it stood before the row 30 rewrite).
- `rowsfix2-m1-base4` (all 40 rows, base pin) and `rowsfix2-m1-guard4` (the 27 rows r2 failed, guard pin): measure runs on 4-CPU Jobs through `/legion/scratch/tmp/tmp.zUgUsSXEL2/run-rows6.sh`. They run at the pushed 616711c4 plus the working copy, with a scratch patch (`measure-deadline.patch`, not in the workspace) that raises each row's deadline from 60 s to 240 s. They give each row's true time on 4 CPUs for the must-move list. They do not count as alone runs.
- Batch 1's control runs (see Status).

## Part A and row 2c: the guard's property and the control

- What the guard reads. At c7a4dcd6, the base leaves a delivery row to release 1 when its post is a comment with no issue and no document. That is `model.OwnerlessCommentSQL` (`model/model.go:3724`), used through `LaterReleasePostSQL`, `LaterReleaseCommentAttemptSQL` and `LaterReleaseIntentSQL` (`model/model.go:3747-3798`).
  - Part A (the base's sweep): the settle passes skip such attempts, at `api/delivery_sweep.go:126` (owed attempts), `:132` (superseded attempts) and `:438`.
  - Row 2c (the base's outbox):
    - the owner order skips such an earlier intent (`outbox/intents.go:168`), so the base's post to S is not held behind release 1's intent;
    - the relay's reads skip such intents (`outbox/intents.go:223, 584, 592, 685`);
    - adoption skips such attempts (`outbox/intents_adoption.go:170`);
    - renewal skips such claims (`outbox/intents_claims.go:40`).
- What release 1 writes: every direct post and broadcast copy goes in as a comment with `issue_key` and `artifact_id` null and `direct_session_id` set (`api/comment_create.go:1055-1058`). The schema's owner check requires exactly one of the three.
- The control, the same patch under both rows' names (`the_base_fails_and_doubles_no_release_one_post_while_it_holds_the_publisher.patch`, `a_base_delivery_is_not_held_behind_a_release_one_intent_in_back_off.patch`): release 1 writes such a comment on the newest issue, with no `direct_session_id`. The rows it writes then lack the property, and the pinned base treats them as its own:
  - Part A: the sweep settles release 1's posts failed, since their comment holds no mention of the target, and may relay them. The row should fail at "none reads failed" or "sent while the base held the publisher".
  - Row 2c: the base's post to S waits behind release 1's backed-off intent of the same owner, so it is not delivered on time.
  - Both rows need the guard pin for their control run.

## Row 30 (index debt), per the architect's decision 75983107 and plan v276 row (30), working copy, not run

- The row asserts that the migrate step recorded P's revision-1 texts: three rows at revision 1, one per block. The pick checks at the present and at the old cut stay.
- A base process, started while the index lease is held, then edits P:
  - its second paragraph changes in place, so the block id must stay the same, which the row asserts;
  - a fourth paragraph is added, which must get a new id, which the row asserts.
- For both blocks, the three Go readers, called from the test binary, must give revision 2's exact text, which is `itemblocks.Split` of the revised body:
  - `refs.CurrentItemBlockText` on the block's node id;
  - `refs.ItemBlockAt` pinned to the revision `comment_block_state` reads;
  - `refs.BlockTexts`, the target texts.
- The covered-block pick must name the changed block, at the present and at a cut taken after the edit. The query is "papa2 papa2x": the revised second block holds those words twice as often as the third block. So a pick that read revision 1's text of the second block would name the third.
- The base process stops before the lease is freed. Once release 1 drains, the arm records revision 2's exact texts of both blocks.
- Control `the_migration_carries_the_index_debt_of_each_moved_post.patch`: `ItemBlockAt` loses its fallback to the body (`refs/item_block_nodes.go`). The changed block then reads revision 1's recorded text and the added block reads nothing, so the row should fail on both.
- New helpers `releaseOneMeaningPick` and `releaseOneBlockIDs`.

## Controls since batch 2's list

- `a_base_repeat_of_a_release_one_keyed_message_write_is_retryable.patch`: `messageRecovery.post()` drops the recovery point's `comment_id`, so release 1's replay of its own keyed write finds no post. This is near the plan's control (a replay of a recovery point with no message id). The row should fail where the same key sent again to release 1 answers the first post.
- Part A and delivery-not-held (2c): no release-1 control yet, and I need your call. Both rows prove how the pinned base, with the guard, handles release 1's rows. A pinned base cannot take a patch, and release 1's only part is the shape of the rows it writes. The one crude control I see: release 1 writes its attempts already failed (`queueMentionAttempt`, 'pending' to 'failed'). That makes "none reads failed" red, but it tests the assertion, not the base.

## Run rowsfix2-r3-guard (20261224T051335Z-e8d0705b385d-dc28; e8d0705b plus the working copy, guard pin, 8 CPUs)

The working copy applied (`patches-applied.txt`: 1). Build exit 0. Log: `merge2/jobs-rows/rowsfix2-r3-guard.art/out/labels/bazel.log`.

**PASSED at the guard pin (10), with each attempt:**
- a_base_plugins_answer_to_a_direct_post_is_refused_on_the_base: 15.2 s
- a_base_repeat_of_a_release_one_keyed_message_write_is_retryable: 19.3 s
- a_base_written_role_message_takes_its_owner_on_reach_after_the_base_stops: 20.5 s. cf33fc9a holds here.
- a_base_written_role_message_takes_its_owner_on_reach_from_a_kept_attempt: 20.9 s. This is the rewrite for decision (2).
- a_base_plugin_holders_answer_to_an_ownerless_role_post_is_stored: 23.2 s
- an_answer_that_meets_a_base_process_reaches_release_one: 25.0 s
- the_base_fails_and_doubles_no_release_one_post_while_it_holds_the_publisher (part A): 41.3 s
- a_base_delivery_is_not_held_behind_a_release_one_intent_in_back_off: 42.6 s
- a_base_message_retry_of_a_moved_post_is_published_once_under_one_key: 44.2 s
- the_base_search_and_reads_give_no_text_of_a_direct_post: 44.9 s

**FAILED (17), each with its cause:**
- Fixtures not recorded (no_route_answers.json, needs a `-update` run at the guard pin): no_route_at_each_new_path (`:1376`) and heads_direct_reply_answers_are_the_fixture (`:1555`). no_route also reads `Connection=""` on every base answer (`:1379`): net/http drops `Connection: close` from the header and reports it as `response.Close`, and the harness's `httpAnswer` (`dispatchProcess.send`, not my file) does not keep `response.Close`.
- Point (5), the base's real answer, waiting on the architect, no want changed:
  - carried pending while the base lives (`:656`): 403 THREAD_FORBIDDEN, want 404. Its table-digest check (`:661`) also sees background writes.
  - deleted on the base (`:3306`): 403 THREAD_FORBIDDEN, want 200.
- Bound (`:911`): the guard pin's base sent its own message intent past the bound (`last read: sent`) instead of failing it. Not diagnosed.
- Index debt (`:2882`): "the texts arm recorded 3 of P's block texts while the index lease was held". Since e8d0705b, the migrate step records the copy's queued block texts before release 1 serves. So this step, and the step that reads P's block through the fallback to the body, can no longer hold as written. This is for Main and the architect; the row is unchanged.
- Vector-pass keeps windows (`:2791`): still no `block_id` on both builds. The start-up passes do run now: the base's indexer wrote windows=15, and release 1's second process wrote windows=1. The row now logs the whole search answer and X's window rows on failure, for r4.
- Each window (`:3050`): a scan embedded 7 message-kind rows in phase 1 and 8 in phase 2, then a SIGTERM wait. Not diagnosed.
- Drained by both (`:3263`): no `refs` row with `from_kind = 'comment'` after either build's drain, then a SIGTERM wait. Not diagnosed.
- Base-noded (`:2213`): the second base's start-up pass ran with `events=0 comments=0`. Since then, the row waits only for the base's node of release 1's post: the base names comments from comment.created events only, and the mirror writes the base's own post's comment with no node. The row also logs both ids. Whether the base reads release 1's event at all is still open.
- Waits that do not fit, to move:
  - row 17 (20 s span, 46.7 s)
  - claims lapse: row 14 (`:2133`, 46.1 s) and carried history
  - carried pending after the base stops (45.9 s)
  - 48 h (47.9 s, before its notice fix)
  - kept_role_copys_end (`kept_expiry_test.go:242`, the base's expiry pass, 46.1 s)
  - killed heads (54.6 s)
- Carried history (`:2522`): release 1's second process could not connect to Postgres (connect timeouts at 05:46:28 in its log), so the copy never ran. That looks like load on the Job, not the row.

## Since the decisions on rows 31/34 (754ca663) and on row 17

- **Pair check with the narrow allowance (rows 30 and 31).**
  - `releaseOneEmbeddedWindows` reads, right before the head's migrations, each `message_block` window that holds a vector, with its content hash, embedded hash and embedded_at.
  - `releaseOneUncopiedWindow` excuses a missing comment twin only for such a window that meets all four conditions:
    - it existed and held a vector before the migrations;
    - it still has the same three values, so no build has written it since;
    - its owner key (`message/<id>#`) sorts after `embeddings_copy.cursor`;
    - the copy has not ended.
  - `releaseOneMovedDiffsAllowing` applies it to the after-step checks: row 30 right after the migrations, and row 31 after each write step.
  - Row 31 now ends with `awaitReleaseOneCopyDone` and the full pairing check. Row 30's check after the drain was already full, after the copy was done.
  - Row 34 has no pair check (it reads queue rows and references), so the allowance has nothing to apply to there.
- **The plan's parking-trigger control for row 31:** `each_window_of_a_moved_post_is_embedded_once.patch` makes `embeddings_park_message` return at once, so no message-side window is parked. Expected red: a scan embeds message-kind rows. Pending windows are never in the allowance, so it cannot hide this.
- **Row 17 is back on the strand seed.** The killed base process stays live in the registry for `processes.LiveWindow` (15 s), so a base process is live from release 1's first pass. Release 1 leaves a carried attempt to a live earlier build (`outbox/intents_adoption.go:89-91`, `processes.EarlierCommentPosts`). With the seed and no kill (r2), release 1's first adoption ran before the base started, and it sent the carried attempt (`:688`).
- **Row 27 keeps the seed with no kill.** In r2 it reached release 1's keep and the answer; its only failure was the base's answer at the a8f01faa pin (`:1919`, 400 OWNER_INVALID, want 403 THREAD_FORBIDDEN), which is the guard's.

## Diagnoses of r2's a8f01faa-pin failures (from code and logs)

- **48 h intent (row 25, `:866`).** Release 1 rereads only every 15 s whether to leave an intent to a live earlier build (`outbox/intents.go:207-213`, `earlierBuildRecheck`), and the SQL update of `created_at` notifies nothing. Fixed in the working copy: after the update, the row sends the notice an intent's insert sends (`pg_notify('dispatch_delivery_intents', '')`), as `releaseOneEndBackOff` already does. Not run yet.
- **Carried pending after the base stops (row 3, `:636`).** The killed base stays live for `processes.LiveWindow` (15 s), and release 1 rechecks every 15 s. So the send comes up to about 30 s after release 1 starts, on top of about 12 s of template and 5 s of strand. That is a time limit, not a defect: a must-move candidate.
- **Claims lapse (carried history `:2535`, row 14 `:2116`).** Both rows wait for `model.DeliveryClaimLapse` (1 minute, `model/model.go:3511`) on purpose, to show the sweeps send nothing again once the claims lapse. They cannot fit in 45 s: must-move candidates. A shorter path would age the claims by SQL, as `ageReleaseOneAttempts` does for pending attempts, but for attempts already settled. That needs the architect's word, so I have not done it.
- **Retry (row 20, `:843`).** `releaseOneAwaitPasses(suggestion-outcomes, 3)` stalled: the last served period stayed at 04:35:36Z. Not diagnosed. Its rerun at the guard pin is in r3.
- **Drained by both builds (row 34, `:3223`).** Neither build wrote a `refs` row with `from_kind = 'comment'` for the direct post. Not diagnosed.
- **Bound (row 26, `:929`).** Release 1's attempt read empty (`Attempt:0`) after the base stopped. Probably the base without the guard; r3 will show it.

## After 6fc5216b (working copy, not committed)

- **forget call sites, per the architect's decision fa94a486 (1):** every call of `forgetReleaseOnePasses` runs with no process of either build running, and each call site's comment says why the row's claim needs no served period.
  - Index debt (row 30): the first two base processes stop before the forget, a new base process takes the later writes, and Z2's held call ends with its process before the migrations.
  - Carried history: the first release-1 process stops before the forget, and a new one serves the rest of the row.
  - The helper's doc states the rule.
- **Decision (2), with the architect's addition 2ebbf5a5:** the no-issue role message stays seeded by SQL in the base's stored shape (`session_id ''`, `releaseOneRoleMessage`).
  - Row 13's kept variant checks that the base's relay publishes the attempt and leaves it pending, and that a later base message to another session arrives on time. After the base stops, release 1 sends the attempt once, kept for R's next holder, and it reads queued. H's answer, the owner, the parties and the reads follow as before.
  - Row 35 checks that the base publishes the no-issue message and leaves attempt 1 pending, and that a later base message to another session arrives on time. After the base stops, release 1 keeps attempt 1. The other legs already use base role messages on an issue.
- **`logOnFailure`:** each process's block-index lines are now also logged when a row fails.
- **Decision (3):** base_alone_embeds_a_parked_window goes on the must-move list (43.6 s at 8 CPUs), unless its 4-CPU alone run says otherwise.
- **Rows 31 and 34: a defect my change caused, not yet fixed; the architect is deciding.** Their phases now start processes under the index lease, which skips release 1's start-up pass, the pass that ran the vector copy. So the pair check after each write step finds message-side windows with no twin ("embeddings has no twin …", r2). Row 31's own claim also needs D edited before the vector pass reaches it. Main proposed (a): the check after each step allows a message-side window the copy has not reached, and the full pairing is checked once the copy is done. These rows are unchanged until the answer.
- **Controls** (merge2/controls/, each passes `git apply --check`). Every batch-1 row now has one:
  - `the_owner_check_refuses_an_unmarked_comment_with_no_owner`: the owner check widened to at most one owner (the plan's).
  - `the_vector_pass_holds_each_owner_key_until_it_commits`: the batch's owner-lock try and its key statement dropped (the plan's).
  - `a_base_settle_settles_the_comment`: the block-state mirror does not carry an update that clears `owed_at` (the plan's).
  - `the_base_alone_embeds_a_parked_window_through_its_twin`: the embeddings mirror carries no written vector back (the plan's).
  - `a_head_answer_to_a_carried_attempt_shows_on_the_base`: the comment-to-message mirror carries no answer.
  - `base_writes_between_the_triggers_and_the_copy_are_equal_after_it`: the message-to-comment mirror carries no body edit.
  - `the_keyword_fill_pauses_at_a_direct_post_on_the_base`: `decodePost` gives a version to a post with no owner (`textversions/rules.go:361`). If `search_text_versions` refuses null owner columns, the row fails on the fill stalling at the direct post rather than on the version count; only its control run will show which.
  - `the_base_relays_a_release_one_reply_in_a_moved_issue_thread_once`: release 1 queues no mention intent (`queueMentionIntents`).
  - `the_base_doubles_no_release_one_post_once_release_one_holds_the_publisher_and_after_a_rollback`: release 1's comment relay records a sent attempt as failed (`relay_comment_intent.go:449`).
  - `the_heads_direct_post_frames_are_the_fixtures`: release 1's frame delivery line drops `target`, which the base's frozen reader refuses.
  - Also written: row 13's three variants, row 27, carried history and row 5.
- `/legion/scratch/tmp/tmp.zUgUsSXEL2/mkcontrol.sh <name> <file> <old-text-file> <new-text-file>` writes a control patch and checks that it applies.

Earlier status: run r2 below finished after the rest of this report was written: the edits compile (build exit 0), and 13 of the 40 rows pass at the a8f01faa pin. No row is moved. Row times are from an 8-CPU Job, not the 4-CPU alone run that counts.

## Run rowsfix2-r2-base (20261224T032211Z-fafa7678bf55-267f; fafa7678, base pin a8f01faa, 8 CPUs, the diff applied)

`patches-applied.txt` shows the diff applied (`patches applied: 1`). Log: `merge2/jobs-rows/rowsfix2-r2-base.art/out/labels/bazel.log`.

**PASSED (13), with each attempt:**
- the_owner_check_refuses_an_unmarked_comment_with_no_owner: 13.0 s
- a_base_written_role_message_takes_its_owner_on_reach_from_the_base: 15.1 s
- the_heads_direct_post_frames_are_the_fixtures: 19.9 s
- the_base_relays_a_release_one_reply_in_a_moved_issue_thread_once: 20.0 s
- a_base_write_after_the_migration_shows_at_once_on_release_one: 21.4 s
- the_vector_pass_holds_each_owner_key_until_it_commits: 24.8 s (was red on the 30 s wait)
- a_head_answer_to_a_carried_attempt_shows_on_the_base: 28.1 s
- the_keyword_fill_pauses_at_a_direct_post_on_the_base: 29.1 s
- a_base_takes_the_role_holders_answer_to_a_moved_reply_after_a_rollback: 31.0 s
- a_base_settle_settles_the_comment: 37.2 s (was red on waits)
- the_base_doubles_…_after_a_rollback (part B): 38.2 s
- base_writes_between_the_triggers_and_the_copy_are_equal_after_it: 38.3 s
- the_base_alone_embeds_a_parked_window_through_its_twin: 43.6 s (was red on waits; close to 45 s)

**FAILED (27).** "Guard" below means the failing step shows the base's behaviour without the guard. Those rows must be judged at the guard pin, `run-rows4.sh <name> <labels> guard`, not run yet this round.
- Guard: plugin's answer (`:1166`, 400 OWNER_INVALID); deleted on the base (`:3266`, same); base search and reads (`:2348`, the base reads a direct post: 200); answer meets a base (`:1103`, no route on every try); keyed write retryable (`:1603`); carried pending, while the base lives (`:661`, the base's Retry changed message_deliveries); no route at each new path and direct-reply answers fixture (fixture not recorded); delivery not held behind an intent (`:504`).
- Owner parties, after_the_base_stops (`:2051`): the parties are still `role:R` right after release 1 names H, though r2 ran at fafa7678, which holds cf33fc9a. Not diagnosed. Possibly the base, beside release 1, settles the move. For OwnerPartiesFix and Main.
- Kept, as I read in the base's code (see "For the architect"): kept_role_copys_end (`kept_expiry_test.go:208`, the ownerless attempt never reads queued). from_a_kept_attempt also failed (14.8 s); its first line is not in the extract.
- Search `block_id` missing on both builds: vector-pass keeps windows (`:2772`); index debt (`:2864`, "meaning hit of P").
- Mirror window twins: "embeddings has no twin of the row keyed …#b1" right after the migrations and after base writes, in index debt (`:2837`) and each window (`:2988`, `:3001`). each window also: a scan embedded 7 and 8 message-kind rows; C's parked window embedded once. A release-1 mirror defect, or the base writing windows the mirror does not pair: not diagnosed.
- Drained by both builds (`:3223`): no reference after the drain, plus a SIGTERM wait at the end.
- Holds base message (`:688`): release 1 sent the base's direct message while a base process served. A head defect, or the base being the outbox holder: not diagnosed.
- Waits still past the budget: carried pending after the base stops (`:636`), 48 h intent (`:866`), bound (`:929`), retry (`:843`), base reply in a moved thread (`:2116`, claims lapse), carried history (`:2535`, claims lapse), base-noded (`:2196`, the base's census gave no node even with the start-up pass), killed heads (53.9 s, timeout), part A (45.3 s).
- Must-move candidates measured so far, with r2's attempt each: the 45 s timeouts above, the index-debt row and each-window row. None is moved. A row that times out has no true time yet.
## Where I stopped

- **Run in flight: `rowsfix2-r2-base`.** It runs all 40 `RELEASE_ONE_TWOBUILD` labels, base pin a8f01faa, at the pushed head **fafa7678**, which includes OwnerPartiesFix's fix cf33fc9a. It runs through my copy of run-rows3.sh, `/legion/scratch/tmp/tmp.zUgUsSXEL2/run-rows4.sh`, which changes only `H=` (f53a601a is now behind the pushed head). Labels file: `/legion/scratch/tmp/tmp.zUgUsSXEL2/all.txt`. When it ends, its output is in `merge2/jobs-rows/rowsfix2-r2-base.art/out/labels/` (`attempts.tsv`, `bazel.log`, `patches-applied.txt`), and the runner log is `merge2/jobs-rows/rowsfix2-r2-base.runner`. Its patch is my diff as it stood at launch (`merge2/jobs-rows/rowsfix2-r2-base.rows.patch`). Every edit below is in it.
- **None of these edits has been compiled yet.** cmd/dispatch cannot be compiled in the pod. I checked them by reading the whole diff, and `gofmt -l` on the changed files prints nothing. A compile error would fail every label of the run.
- **The first baseline run gave nothing.** `rowsfix2-r1-base` (f53a601a, the earlier diff) failed at once: f53a601a was not yet pushed. Its rerun lost its spot node and restarted at attempt 2. I stopped it with SIGTERM to the runner, which deleted its Job ("deleted job builds/legion-rt-lhjnw"), and launched r2 with more fixes in it.

### What remains, in order
1. Read r2: each row's status and attempt time. Fix what it shows, including any compile error. Rerun the changed rows, then run under the guard pin (`… run-rows4.sh <name> <labels> guard`).
2. Send Main the batches that pass, with their control patches. Send the must-move list with r2's measured times. Main's budget fact: same_test already measures 1112 s and previous_test about 1029 s of the 1350 s ceiling, so moved rows must be split between the two targets.
3. Write the controls still missing (see "Controls").

## The vector-pass diagnostic and the cause of the base's late embed (item 2)

- Run `rowsfix-diag-vp2` = `20261224T020010Z-33e9d11024ce-261d` (at 33e9d110, deadline raised to 300 s). The row failed after 96.6 s, past its precondition. Timeline from its `diag` lines (`merge2/jobs-alone/rowsfix-diag-vp2.art/out/labels/bazel.log`):
  - The base was ready at 3.9 s.
  - Its block-index pass ran at its start (02:37:39.196, period 02:37:30).
  - X was written at 4.2 s, just after that pass.
  - The next pass came 30 s later (02:38:09.352, `windows=2`), so X's windows existed only at 33.9 s.
  - X was embedded at 38.8 s, about 5 s after its windows.
  - Release 1's drain also took 30.2 s ("row actions" after `head boot`).
- **Cause, from the base's code.** The block index runs at a process's start, then every 30 s (`a8f01faa:docs/block_index.go:121-133`, `duty.RunLeasedAfterEachPassTo`). A pass skips its period, and waits a full interval, when `duty_passes` already records that 30 s wall-clock period as served (`a8f01faa:duty/exclusive.go`, `periodServed`, `periodBoundary`). It also waits a full interval when another session holds the lease. Both builds use the lease name `block-index`.
- **Two more causes of 30 s waits:**
  - Every clone of the roll's template kept the template's own `duty_passes`. A row's first process in the same 30 s period as the template's seed boot therefore skipped its first pass.
  - A `holdIndex` taken while a process starts makes that process wait a full interval after the hold is freed.
- **Still open from the diag:** both builds' searches found X by W2's words with no `block_id` (`:2624` at 33e9d110). Not diagnosed. r2 runs the row again.

## Changes in the working copy (none committed; all in packages/envoy/cmd/dispatch/)

1. `twobuild_release_one_roll_test.go`
   - The template deletes `duty_passes` after its seed, so no row's first process skips its first pass.
   - New `forgetReleaseOnePasses`, which deletes `duty_passes`.
   - New `awaitReleaseOnePassRecorded`, which waits until a lease records a served period.
2. `twobuild_release_one_index_test.go`: new `writeThenStartIndexedBase`. It starts a base while the test holds the index leases, so that base skips its first pass, has the row write through it, then frees the leases and starts a second base, whose first pass at its start indexes and windows what was written. This uses only the base's startup pass, as decision 3ce34cd1 allows.
3. `twobuild_release_one_test.go`:
   - Rows 28, 29, 31, 33 and 34, base settle (32), and index debt (30): their base writes now go through `writeThenStartIndexedBase`, or through `forgetReleaseOnePasses` and a new process of the build that drains. The phases of 31 and 34 now hold the leases before their processes start, and the drainer's build drains at a fresh process's first pass.
   - Row 32: release 1's tick is now awaited by `awaitReleaseOnePassRecorded` after a forget, in place of `releaseOneAwaitPasses(…, 1)`. That call waits for a period that begins after the call, which is always about 30 s.
   - Row 22 (base-noded): holds the block-index lease while release 1 and the first base process start, then starts a second base process. Release 1's served period would have made the base's pass skip.
   - Row 5: the base's search_items fill runs once at a process's start and never after it reads done (`a8f01faa:api/leased_fill.go`, `runLeasedFill` returns). So after the reset, the row starts a new base process to run it. Before, the row's wait could never end.
   - Carried history (7): after the census lease is freed, the row forgets passes and starts a second release-1 process, whose first pass runs the vector copy. Its start was held by the census lease. It also reserves 2 slots.
   - Rows 17 and 27: their data is seeded with no killed base (`seedReleaseOneCarried`), because a killed base stays live in the registry until its window lapses. Release 1 relays a base message intent only once no base is live, and row 17's "last base process ends" would come only after that lapse. Neither row reads the stranded attempt.
   - Row 17: its two consecutive 20 s spans are now one span that checks both posts.
4. `twobuild_release_one_harness_test.go`:
   - `requireNoSend(t, span, what, posts...)`, which checks several posts after one span. Its 2 callers are updated.
   - From the earlier worker, not yet run: the listener stand-in answers an unclaimed role with `Answering: true`.
5. From the earlier worker, not yet run: the carried history row's search want follows decision dbb776c8, and `releaseOneSearchAt`.

No production code was edited. BUILD.bazel is unchanged.

## For the architect

- **Forgetting served periods by SQL.** `forgetReleaseOnePasses` deletes `duty_passes`. It runs in the template, while no process serves, and once (row 30) while base processes serve. It changes no build and no assertion. It lets a new process make the pass every process makes at its start, rather than skip a period that an earlier process of the row served. Please confirm this counts as "behaviour the pinned base already has".
- **The kept role rows: a base behaviour that I read, not yet seen in a run.** Neither pin can append any event of a message with no issue that goes to a role: `agentEventSessionID` refuses a non-session target as "ownerless event requires session target" (`a8f01faa:events/broker.go:288`, the same at `c7a4dcd6:events/broker.go:442-466`).
  - The base's relay builds its receipt with `Target: messageTarget(message.Target)`, which is `role:R` (`a8f01faa:api/message_delivery.go:536-545`). So it sends or publishes such an attempt, and then never settles it.
  - Release 1 takes a holder's answer to a kept role attempt only where that attempt reads `queued` (`api/comment_delivery.go:218-226`, `keptRoleAttempt`).
  - So these steps cannot pass as written at either pin: row (13)'s kept variant with the base holding the publisher, and row (35)'s step for the role message on no issue (its attempt is to read queued under its kept copy). r2 will show it. No want is changed.
- **Listener stand-in:** it now answers `Answering: true` for an unclaimed role. Without it, both builds fail a send to an unheld role instead of keeping it.

## Controls (merge2/controls/)

Each patch below passes `git apply --check` on the workspace.

- New `the_carried_history_reads_on_the_head_alone.patch`: `refs/comment_nodes.go:187` writes no restated nodes. That is the plan's kept control, ported because cf33fc9a moved the restatement there. The old patch on `graphcensus/comment_pass.go` no longer applies. Expected red: the parties after release 1 names S (`:2472` region).
- New, row (13), the three `a_base_written_role_message_takes_its_owner_on_reach_*.patch`:
  - `after_the_base_stops` and `from_a_kept_attempt`: a copy of Main's `TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner.patch` (`relay_comment_intent.go:399` `return nil`). The relay and the kept answer both go through `moveCarriedOwner`. Expected red: the parties right after release 1 names H.
  - `from_the_base`: the plan's "trigger that records no owner move". `mirror_move_owner` keeps its update and drops its insert into `comment_owner_moves` (`20261223091100_mirror_functions.up.sql:193-204`). Expected red: after release 1's census tick, the parties are still the author and `role:R`.
- Replaced `the_base_search_and_reads_give_no_text_of_a_direct_post.patch` with the plan's control: `search_items_comment_owner` keeps the row (`return new`). Expected red: after the base's queue drain, search_items holds direct-post rows. The earlier EventBody patch was replaced.
- New `a_base_plugin_holders_answer_to_an_ownerless_role_post_is_stored.patch` (the plan's): the comment reply route refuses a post with no issue and no document. Expected red: "release 1 stores the holder's answer".
- Unchanged from before: `vector_pass_keeps_the_windows_the_head_wrote`, `a_base_takes_the_role_holders_answer_to_a_moved_reply_after_a_rollback`, `a_base_write_after_the_migration_shows_at_once_on_release_one`, `a_base_message_retry_of_a_moved_post_is_published_once_under_one_key`.
- Still to write: every other row's control. Follow the plan's named control where there is one (list extracted from plan-latest.md line 422). Rows 1, 2c, 2b, 8, 9, 10, 12, 14, 17, 18, 19, 20, 21, 22 and 25 have none named.

## Checks run

- `gofmt -l packages/envoy/cmd/dispatch/twobuild_release_one_*_test.go`: no output.
- No Bazel. No compile, because cmd/dispatch is not compiled in the pod. Job runs: rowsfix2-r1-base (no evidence, stopped) and rowsfix2-r2-base (in flight).
