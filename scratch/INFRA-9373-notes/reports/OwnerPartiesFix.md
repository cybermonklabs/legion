# OwnerPartiesFix (round 4): release 1 rewrites an ownerless role post's node parties when it names the owner

Result: DONE_WITH_CONCERNS (see "Concerns").
Test summary: the new api test passes, and fails in both of its cases with the rewrite removed. The census comment-pass tests, the sizing test, the api route test for ownerless posts, the storewriters and indexwriters rules, and the storewriters test all pass.

## The failing row and its cause

Two-build row (13), `TestABaseWrittenRoleMessageTakesItsOwnerOnReachAfterTheBaseStops` and `...FromAKeptAttempt` (`packages/envoy/cmd/dispatch/twobuild_release_one_test.go:2046-2048`): once release 1 names H, the node's parties are still `[person:alice role:R]` before the next census tick, and the row wants `[person:alice session:H]`.

Cause, at 62dda5fc plus this round's working copy:

- Each release-1 path that first writes a session onto an attempt of an ownerless carried post calls `moveCarriedOwner`:
  - the relay's resolution: `recordCommentIntentResolution`, `api/relay_comment_intent.go:506-509` at the old line numbers;
  - the relay's settle: `settleRow`, then `moveOwnerOnto`, `:365`, `:375`;
  - a role holder's answer to a kept attempt: `answerCommentDelivery`, `api/comment_delivery.go:1148-1154`.
- `moveCarriedOwner` (`:390-398`) ran only `select mirror_move_owner(head, session)`.
- `mirror_move_owner` (`store/migrations/20261223091100_mirror_functions.up.sql:192-204`) sets `direct_session_id` and inserts a `comment_owner_moves` row. It writes no node.
- Only the census's comment pass restates the node from that row (`graphcensus/comment_pass.go` `restateOwnerMoveBatch`, old `:104-174`).

Spec v37 line 255 needs the move and the node's parties in one transaction on release 1's paths. The mirror trigger (the base path) still writes no node, and the census still restates the parties at its next tick. The architect's decision (dispatch://INFRA-9373/comment/dbb776c8, (a)) says the same.

## The change

1. `packages/envoy/internal/dispatch/refs/comment_nodes.go`: new `RestateOwnerMoves(ctx, tx, ids)`, the census's owner-move restatement moved here unchanged, so that the census and release 1 use one path:
   - `LockCommentOwners`;
   - read `comment_owner_moves` with the comment's scope (`CommentScopeColumns`) and the node's `made_by`;
   - one `graphstore.Write` of each comment node that exists, with `Restates` and `KeepsCause`, `MadeAt` set to the move's time and `SourceEvent` set to `NoEvent`;
   - delete the moves it read, by `(comment_id, moved_at)`.

   It returns at once for empty ids. The skip of refused parties now calls `graphstore.PartiesValue` directly, as the census's `partiesRefused` did. I put the helper in `refs` because the api library already depends on `refs`. Importing `graphcensus` from api would need a BUILD.bazel change.
2. `packages/envoy/internal/dispatch/graphcensus/comment_pass.go`: `restateOwnerMoveBatch` now begins a transaction, calls `refs.RestateOwnerMoves` and commits. The unused imports are gone. The census does the same statements in the same order.
3. `packages/envoy/internal/dispatch/api/relay_comment_intent.go`: after `mirror_move_owner`, `moveCarriedOwner` ends with one removable step, `return restateMovedThread(ctx, tx, head)`. That step reads the `comment_owner_moves` rows of the head's thread (`c.id = head or c.reply_to = head`), which are the rows the same predicate in `mirror_move_owner` just moved. It then calls `refs.RestateOwnerMoves` in the same transaction. All three release-1 callers above reach it, so `comment_delivery.go` needed no edit. The move stays once-only: `mirror_move_owner` moves only rows with `direct_session_id is null`, and the moves are deleted once restated. With no node yet, the move is deleted and the census's `writeCommentRows` states the node from the current owner under the same comments-row lock, as the census's own arm already did.
4. Registers:
   - `packages/envoy/internal/dispatch/graphstore/graphstoretest/sites.go`: the site `graphcensus/comment_pass.go#restateOwnerMoveBatch` becomes `refs/comment_nodes.go#RestateOwnerMoves`. The driver is the same, `graphcensus#TestTheCommentPassTakesTheStoreLockOrder`. The comment names release 1's caller.
   - `packages/envoy/internal/dispatch/graphcensus/sizing_test.go`: the owner-move drive (`ownerMoveDrive` and its `Sites`) names the new site.
   - `packages/envoy/internal/dispatch/graphcensus/comment_pass_lock_steps_test.go`: the doc comment names the new site.
   - `packages/envoy/internal/lint/indexwriters/indexwriters.go:159`: the key `graphcensus/comment_pass.go#restateOwnerMoveBatch` becomes `refs/comment_nodes.go#RestateOwnerMoves`, with the same description. Main approved this change.
5. New test file `packages/envoy/internal/dispatch/api/release_one_owner_parties_test.go`: `TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner`, on `newDirectPostRig`. The rig's listener names S (`s-alpha`) as the holder of `r-alpha`. No census pass runs in the api test server; only `cmd/dispatch` starts `RunBlockIndexReconciliation`. Each case runs one `graphcensus.WriteOwedObjectNodes` and requires the node to hold `[person:alice role:r-alpha]`. Then release 1 names S, and the test requires `direct_session_id = S` and the node to hold `[person:alice session:s-alpha]`, with no census pass after the move. The cases:
   - The relay: a base-shaped message to the role, with a pending attempt that has no session and a message-kind intent held in a one-hour back-off (as row 13 writes it). After the census pass the test ends the back-off, wakes the relay and waits for the intent to settle.
   - The kept attempt: `ownerlessRolePost` (attempt 1 queued, no session), then S's `POST /api/v1/comments/{id}/reply` under the agent bearer.

### Files outside the first scope

All files I changed outside the assignment's first list:

- `refs/comment_nodes.go` and `graphcensus/comment_pass.go`: "the package that writes a comment node's parties".
- `graphcensus/comment_pass_lock_steps_test.go`: doc comment only.
- `graphcensus/sizing_test.go`: the drive's site name.
- `graphstore/graphstoretest/sites.go`.
- `internal/lint/indexwriters/indexwriters.go`: Main approved it in this run.

I changed no BUILD.bazel, migration, `cmd/**`, `envoy-client/**` or `outbox/**` file. The imports added are `refs` in api's `relay_comment_intent.go`, which api's go_library already depends on, and `graphcensus` in api's test file, which api's go_test already depends on.

## Commands and outputs

All runs are from the workspace root, through `/legion/scratch/tmp/impl/slot.sh`, with `GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"`.

New test, with the fix. This is the last run, together with the existing route test:

```
go -C packages/envoy test -count=1 -v -run '^(TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner|TestEveryCommentIDRouteActsOnADirectPostByItsRule)$' ./internal/dispatch/api
--- PASS: TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner (6.33s)
    --- PASS: TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner/the_relay_sends_the_role's_attempt_to_S (1.26s)
    --- PASS: TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner/S,_the_role's_holder,_answers_the_kept_attempt (1.30s)
--- PASS: TestEveryCommentIDRouteActsOnADirectPostByItsRule (23.13s)
PASS
ok  	github.com/sjawhar/envoy/internal/dispatch/api	23.896s
```

`TestEveryCommentIDRouteActsOnADirectPostByItsRule` is the existing test of the holder's answer on a carried role post that no session owns. It also runs the wrong callers: an open viewer, T outside the conversation, and a person. Each is refused and stores nothing.

Control, `/legion/scratch/tmp/impl/merge2/controls/TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner.patch`, which replaces `return restateMovedThread(ctx, tx, head)` with `return nil`. I applied it with `patch -p1`, ran the test, then reverted it with `patch -p1 -R`:

```
go -C packages/envoy test -count=1 -v -run '^(TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner)$' ./internal/dispatch/api
=== RUN   TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner/the_relay_sends_the_role's_attempt_to_S
    release_one_owner_parties_test.go:65: the node once release 1 named the owner, with no census pass since: the node of 6b910cb8-861f-4af4-90ac-4fe868e00777 holds parties ["person:alice" "role:r-alpha"], want ["person:alice" "session:s-alpha"]
=== RUN   TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner/S,_the_role's_holder,_answers_the_kept_attempt
    ... status=201 ... route=/api/v1/comments/{id}/reply ... caller=s-alpha
    release_one_owner_parties_test.go:65: the node once release 1 named the owner, with no census pass since: the node of db242dfc-5347-4694-a37d-d3c49fc6b636 holds parties ["person:alice" "role:r-alpha"], want ["person:alice" "session:s-alpha"]
--- FAIL: TestReleaseOneRestatesTheRolePostsPartiesWhenItNamesTheOwner (2.17s)
    --- FAIL: .../the_relay_sends_the_role's_attempt_to_S (0.46s)
    --- FAIL: .../S,_the_role's_holder,_answers_the_kept_attempt (0.39s)
FAIL	github.com/sjawhar/envoy/internal/dispatch/api	2.740s
```

In both cases the owner check, which comes first and stops the test on failure, passed. Each case failed only at the parties check, so the control fails for the reason row (13) names.

Census comment pass, the restatement's lock order, and the sizing test that holds the register to its drives:

```
go -C packages/envoy test -count=1 -v -run '^(TestTheCensusPassRestatesAnOwnerMovedByTheMirror|TestTheCommentPassTakesTheStoreLockOrder|TestTheCensusPassStatesEachNodelessCommentsGraphFacts|TestTheSizingCountsEveryTupleTheWritersAppend)$' ./internal/dispatch/graphcensus
--- PASS: TestTheCommentPassTakesTheStoreLockOrder (2.25s)
    --- PASS: TestTheCommentPassTakesTheStoreLockOrder/restateOwnerMoveBatch_takes_no_owner_lock_and_no_comments_row_for_a_post_on_no_issue,_then_the_post's_node_row (1.10s)
    --- PASS: TestTheCommentPassTakesTheStoreLockOrder/fillDirectPostParties_takes_no_owner_lock_and_no_comments_row,_then_the_node_row_and_the_parties_tuple (1.15s)
--- PASS: TestTheCensusPassStatesEachNodelessCommentsGraphFacts (4.60s)
--- PASS: TestTheCensusPassRestatesAnOwnerMovedByTheMirror (1.03s)
    sizing_test.go:1252: store writer refs/comment_nodes.go#RestateOwnerMoves, run by the drive refs/comment_nodes.go#RestateOwnerMoves, from the comment pass's owner moves, which appended 1 parties out of a comment node
--- PASS: TestTheSizingCountsEveryTupleTheWritersAppend (105.11s)
ok  	github.com/sjawhar/envoy/internal/dispatch/graphcensus	115.363s
```

Code rules, for the two registers I edited. I built `cmd/code-rules` into a `mktemp -d` directory and ran vet only on the three packages that changed:

```
go -C packages/envoy build -o $tmp/code-rules ./cmd/code-rules
go -C packages/envoy vet -vettool=$tmp/code-rules -storewriters -indexwriters ./internal/dispatch/refs ./internal/dispatch/graphcensus ./internal/dispatch/graphstore/graphstoretest
vet rc=0
```

To show that the rules judge `refs`, I added a throwaway `refs/zz_rule_probe.go` with an unlisted `graphstore.Write`. Both rules reported it (rc=1), then I deleted the file:

```
internal/dispatch/refs/zz_rule_probe.go:12:9: indexwriters: refs/zz_rule_probe.go#ruleProbe writes "graphstore.Write" and is in no register of the index passes ...
internal/dispatch/refs/zz_rule_probe.go:12:20: storewriters: refs/zz_rule_probe.go#ruleProbe writes the store ... graphstoretest.StoreWriteCallSites does not list it ...
```

Lint packages:

```
go -C packages/envoy test -count=1 -run '^(TestAStoreWriterOffTheRegisterIsReported)$' ./internal/lint/storewriters ./internal/lint/indexwriters
ok  	github.com/sjawhar/envoy/internal/lint/storewriters	12.727s
?   	github.com/sjawhar/envoy/internal/lint/indexwriters	[no test files]
```

`gofmt -l` of every changed Go file listed none.

## Not run, and concerns

- I did not run the two-build rows in `cmd/dispatch` (`TestABaseWrittenRoleMessageTakesItsOwnerOnReach{FromTheBase,AfterTheBaseStops,FromAKeptAttempt}`): the brief forbids compiling `./cmd/dispatch` in the pod. The api test runs the two release-1 paths those rows check: the relay naming the holder, and the holder's answer to a kept attempt. Not tested here: the row's `headPublishes` case, where release 1 starts before the base.
- I ran no whole-package suite, and not the whole code-rules vet over `./...`.
- No api lock-step test follows the restatement inside release 1's transactions. The register lists one site, `refs/comment_nodes.go#RestateOwnerMoves`, and its driver is the census's `TestTheCommentPassTakesTheStoreLockOrder`. In release 1's three paths the transaction takes rows in this order:
  1. the attempt's `comment_deliveries` row;
  2. the thread's `comments` rows, through `mirror_move_owner`'s update;
  3. the same `comments` rows through `LockCommentOwners`, which returns at once because the update already holds them;
  4. the node rows.

  Comments rows before node rows is the census's order. Every writer of such a node takes the comment's row first. [INFERENCE] So no new lock cycle exists, but no test holds each step of the api paths. If Main wants that proof, `TestEveryApiStoreWriterTakesTheStoreLockOrder` would need a case for an ownerless carried post in the relay and in the answer.
- The restated parties are stated at the sentinel and keep the node's cause, as the census states them. On release 1's relay settle, the receipt event that the same transaction appends does not cause them. That keeps the one path the assignment named.
- `store/README.md:601` still says the census restates the moves that the mirror records for a base write. That is still true, so I did not change it.
