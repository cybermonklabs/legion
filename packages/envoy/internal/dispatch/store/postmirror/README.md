# Post mirror model

[`post_mirror.qnt`](post_mirror.qnt) models the mirror of a moved post's two sides while the base and release 1 serve one database.
A moved post is a message of the base and the comment of the same id.
The mirror triggers (migrations `20261224170023` to `20261224170055` and `20261224170106` to `20261224170108`, their functions in `20261224170020` and `20261224170104`) carry each write of one side to the other in the writer's transaction, under that transaction's mirroring guard (`dispatch.mirroring`), once the arm (`20261224170109`) has set `mirror_carry_armed`; before it they make no twin.
The one write they do not carry is a delete of a kept delivery's expiry record (`kept_delivery_expiries`), whose twin stays (`storetest.MovedPair.UncarriedDelete`).
The copy of the moved posts (`store.CopyMovedPosts`, a release pass after every migration, in committed batches) and release 1's vector copy (`docs.CopyMovedEmbeddings`) carry what the base wrote before.
[`storetest.MovedPairs`](../storetest/moved_posts.go) names every pair the mirror keeps equal; the model holds four of them.

## What the model holds

Three posts:

- `p1`, a message on an issue: its reference-queue mark (`refs_grammar_owed`) is a pair of a `message` row and a `comment` row.

- `p2`, a direct message to a session, with attempts: its mark is owed on the comment side alone, since the base owes no reference of a message with no issue.

- `d`, a post release 1 writes that starts a direct conversation: it has no message side.

For each post and side, the state holds the row (its body version and whether it is deleted), attempts keyed by the post-wide legacy alias `k`, the mark, and one window (`embeddings`), with whether it holds its vector and whether the parking holds it from every scan.
Each attempt holds its own literal target and target-local number `n`, whether its physical identity has been assigned, its state and its resolved session.
The comment side's key is the modeled `post_attempt`; the message side's full address is its independent `(comment_target,comment_attempt)` witness beside the unchanged legacy primary key.
Before import, the original message's unassigned witness is distinguished from an assigned witness.
The originating writes retain their returned `(post,k) ↔ (post,target,n)` associations separately from both sides.
Each build has at most one open transaction, on one post: its view of that post's two sides, the triggers still to fire in it, and the mirror's entries under its own guard.
Each of the two literal targets, `session:s1` and `role:reviewer`, has at most two attempts; each post has at most four aliases.
The second target starts at local attempt 1 even when its post-wide alias is greater than 1.
The identity invariant checks distinct full addresses by comparing their set cardinality with the alias-key cardinality.
It checks preservation of every returned alias against the union of committed and open-transaction alias sets.
These checks retain the pairwise uniqueness and per-origin existence obligations without rescanning the same attempt maps for every pair or origin.
Each committed post and each transaction checks its distinct attempt-map values once; both physical sides remain in the check whenever their maps differ.
The copies run in the order of the copy's steps: `rows` (the `comments` step and the steps that end the copy of messages), `windows` (the `embeddings_park_and_twin` step, which parks each pending message window that stands and twins it), `attempts` (the copy of `message_deliveries`), `marks` (the `refs_grammar_owed` steps with the rest of the copy), and `vectors` (the vector copy).
The windows' mirror and parking stand from before the arm, so the model's windows mirror is in place from its initial state; it carries a vector once the moved post's comment row stands, after `copyEnd` or a base write that carries the post whole, and before that an embed changes its own window alone.
A window embedded after `copyEnd` and before `copyWindows` reaches its twin through the mirror, and `copyWindows` then parks and twins only the pending windows that stand.
Release 1 serves once the copy is done, so its actions wait for `marks`; the base serves throughout.

## Actions

| Action | What it stands for |
| --- | --- |
| `write` | A build opens a transaction and writes its own side: the base edits, deletes, adds an attempt to or settles an attempt of a message; release 1 edits, deletes, adds an attempt to, takes or withdraws an attempt of a comment. New allocation advances only its literal target's local series and allocates a fresh post-wide alias. The post-wide single-acceptance constraint permits at most one take. A body write owes the mark on the writer's side (`messages_refs_grammar_owed` on an issue, `comments_refs_grammar_owed_*` always). |
| `fire` | One trigger fires in the writer's transaction: `messages_mirror` or `comments_mirror` for the row, `message_deliveries_mirror` or `comment_deliveries_mirror` for an attempt, `refs_grammar_owed_mirror` for the mark. Outside the guard it writes the twin where it differs, carrying a message the copy has not reached whole first (`mirror_carry_message`); under the guard it returns at once. A write it makes of `p2`'s comment row owes `p2`'s mark, since the owed-record triggers owe a comment of no issue and no document under the guard too. |
| `commit` | A build commits once every trigger fired. |
| `drain` | A build's drain claims a post's mark on one side, indexes the post and settles the mark, whose delete settles the twin (`mirror_owed`). The base drains either side, release 1 the comment side. |
| `embed` | A build's embed scan claims an eligible window (pending, due, not parked) and writes its vector, which `embeddings_mirror` carries to the twin once the post's comment stands. The base scans either side, release 1 the comment side. |
| `copyStart`, `copyEnd` | A batch of the copy of messages: its statement takes its snapshot, writes may commit while it runs, and it writes each moved post's comment row from the message row it locks `for share`; a write that changes `p2`'s comment row owes `p2`'s mark. |
| `copyWindows`, `copyAttempts`, `copyOwed`, `copyVectors` | The other copies, each one batch with no transaction open. |
| `route` | Three committed transitions on `p2`: remove the role mention without deleting its history, change its attempts' resolved session, then restore the mention and give both target series the same resolved session. Historical callbacks still name the stored exact address. |

## Properties

| Property | Kind | Meaning |
| --- | --- | --- |
| `sidesEqualAfterCopy` | hold | Once every copy has run, each moved post's two sides are equal: row, attempts, window and, for `p1`, the mark. |
| `noEcho` | hold | A write the mirror makes fires no further mirror. |
| `noLostWrite` | hold | A write that commits while the copy of messages runs stands after it. |
| `onlyMovedPostsMirror` | hold | `d` gets no message side. |
| `owedTogether` | hold | After each commit, `p1` owes on one side exactly while it owes on the other, once the copy of the marks has run; a direct post owes on the comment side alone. |
| `indexedOnce` | hold | No drain indexes a moved post whose mark another drain settled since the write. |
| `embeddedOnce` | hold | At most one row of each window is eligible, so each text is embedded once. |
| `writeDuringCopy` | witness | A write commits while the copy of messages runs, and the copy then commits. |
| `embedBeforePark` | witness | `p1`'s comment row and its window's vector stand after `copyEnd` while `copyWindows` still waits: an embed before the park reached the twin through the windows' mirror. |
| `stableAttemptIdentity` | hold | Every committed or open-transaction attempt keeps the full address returned by its originating write, distinct local addresses have distinct aliases, and no returned attempt disappears. After readiness every attempt has assigned identity. The property does not infer identity from equal twins or sessions. |
| `targetLocalSeries` | witness | The moved post has local attempt 1 for both literal targets, different legacy aliases, and matching independent message witnesses. |
| `mentionSessionTransition` | witness | The mention removal, session change and mention restoration complete while both target-local series retain their original addresses. |

## Faults

Each patch under [`faults/`](faults/) plants one fault in the model; the manifest names the hold it breaks.

| Fault | Violates | What the patch does |
| --- | --- | --- |
| `one-direction` | `sidesEqualAfterCopy` | The comment-to-message mirror writes nothing. |
| `settle-one-side` | `owedTogether` | A drain's settle leaves the twin's mark. |
| `twin-eligible` | `embeddedOnce` | The park-and-twin step leaves the pending message window unparked beside its eligible twin. |
| `copy-without-share` | `noLostWrite` | The copy of messages writes the rows its snapshot read, not the ones it locks. |
| `echo-guard-off` | `noEcho` | The triggers ignore the guard, so the twin's write fires its own trigger. |
| `swapped-association` | `stableAttemptIdentity` | The commit exchanges the addresses stored under aliases 1 and 2 in both twins while retaining their payloads and originating returned-address evidence. Side equality alone accepts that synchronized exchange; the origin comparison rejects it. |

## The replay

`TestTheMirrorAgreesWithItsModel` ([`replay_test.go`](replay_test.go)) replays twelve traces at seed `0x51a7` on Postgres.
Each trace gets a database migrated through the base, holding the base's original rows, then through every migration of this release, before the copy, then release 1's post `d`.
Each `write` is SQL on the build's own connection, in a transaction that stays open until the model commits it, so the real triggers mirror it; `fire` sends nothing, since Postgres fires each trigger inside the statement.
Fresh attempt writes take the real PATT advisory key and set the approved transaction-local fixture entry state, call `public.reserve_post_attempt`, retain its actual returned pair, and insert that pair.
The seed of `d` also retains its actual allocator result independently of the delivery tables; the pre-migration seed of `p2` remains a base write.
The replay proves this SQL contract, not integration with the compatible base's `store.EnterPostAttemptWrite`, which this source does not supply.
Each `drain` deletes the mark `for update skip locked`, each `embed` writes the vector of a row that is pending and due, and each copy action runs the copy's committed batches through the steps it stands for (`store.CopyMovedPosts` with `StopAt`); `copyVectors` runs `docs.CopyMovedEmbeddings` until it answers done.
The routing transitions remove and restore the literal mention and change stored delivery sessions without deleting any attempt.
After every step the test reads each side's physical identities and payload independently, compares them with the model, checks both directions of every assigned twin relation, and checks each address against retained originating evidence.
Comment attempt reads include every target and reject missing or repeated aliases; message reads retain the distinction between an unassigned original witness and an assigned witness.
Two instruments make the rest visible.
`mirror_thread_head`, renamed and wrapped, holds the copy of messages in its batch, when the batch's statement reads the pause post's thread head, a message older than every post of the model, after the statement took its snapshot and before it read or locked any post of the model, until the model ends the copy.
`model_echo_probe` takes a row for each call of `mirror_enter` (renamed and wrapped) made while the guard is already on, an entry no trigger that respects the guard makes; the test compares its count with the model's echoes.
The test fails where no trace took an action, one of the nine writes, a write during the copy, an embed of `p1`'s window between `copyEnd` and `copyWindows` (`embedBeforePark`), a moved post's unequal local-number/legacy-alias pair, or any of the three mention/session transitions.

Install the pinned Quint tools as described in [Tools](../../../../../../tests/models/README.md#tools), then run from the repository root:

```sh
DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" go -C packages/envoy test -count=1 -run '^TestTheMirrorAgreesWithItsModel$' ./internal/dispatch/store/postmirror
go -C tools run ./models/cmd/models run post-mirror --depth sim --seed 0x51a7 --samples 2000 --steps 40
```

## CI input contract

CI selects the replay and all twelve formal-model leaves when the model, a fault patch or the described production code changes.
The described code includes the mirror and arm migrations, the alias and independent-witness unique indexes, the copy's prerequisite migrations, the committed row/window/attempt/owed copy and the vector copy through its completion read.
The catalog's `post-mirror.code` names those files, and `manifest_source_paths` makes them inputs to catalog validation and the formal checks.
The vector-copy source is exported from `docs` directly; `store` does not depend on `docs`.

The replay and shared trace driver (`modelreplay/cache.go`, `itf.go` and `quint.go`) reach the post-mirror formal leaves through `driver_inputs`.
They stay outside shared catalog reads, so a driver-only edit does not select unrelated formal models.
The replay's `manifest_paths` input includes the README, model and fault patches.
Both surfaces remain small, short, non-manual checks with 60-second deadlines.
The replay keeps twelve traces and samples, seed `0x51a7`, and 60 steps per trace.
Formal CI keeps seed `0x51a7`, 2,000 samples, 40 steps, and its 45-second limit.
Each formal leaf reserves two CPUs and limits the checker pool to two slots, so the simulation and scripted tests can overlap without one leaf reserving all four CPUs of the CI runner.

## What the model leaves out

- Replies: a release-1 reply in a moved thread, which the mirror carries to the message side, and a base reply, which it carries to the comment side.

- Mention payloads beyond the role mention's presence and resolved session, blocks, block state, body history and every other pair of `storetest.MovedPairs`; `TestEveryWriteToAMovedPostReachesTheOtherSide` writes each of them.

- The other eight owed-record queues, which share `mirror_owed_queue` with `refs_grammar_owed`.

- A window's text: each post has one window whose text never changes, so the model's embeds and copies move vectors and parking alone.

- The owner a role post takes from its first attempt, and its `comment_owner_moves` row.

- The row of `comment_acceptances` that an accepted attempt gives its comment.

- A lock cycle between two writers, which Postgres ends by aborting one; the model gives a post to one open transaction at a time.

- The copy's retry of a batch after a lock timeout or a deadlock, and a crash between a write and its commit.

- Creation-event send ordering and Retry eligibility: these retain their production API/outbox rules and are proved there, not replaced by a scheduling rule in this model.

- The compatible base's shared entry helper, activation drain and real two-build integration.

- Payload fields beyond the modeled state and resolved session, and the complete original-history range cases covered by the focused storage tests.
