**Outcome:** No step that the Dispatch server starts by itself to index, repair or clean up holds an issue for longer than 5 s, and the comments, edits and status changes that wait go before the next batch.

**Why:** The server indexes documents, writes search windows, repairs the graph and refreshes excerpts in the background. Each of these steps locked the issue for as long as it needed, and every write on that issue waited behind it (INFRA-7364, requirement R12). And 44 documents never completed their index, because their text is not that of their newest version.

**Change:**
- These steps now run through `store.Pool.InBackground`: the block index, the search windows and the repair of their block IDs, the blocks and references of comments and asks, the mark of copied posts that are to get search windows (new on `main` with #11493), the excerpts of references, the event cursor, the repairs of the graph and of parent statuses, and the close of a deleted document's room. Of those closes, at most eight for one issue wait for their turn at once. Each lets the writes that wait for the same issue go first, for up to 5 s. Then it takes its place behind the writes that came before. The steps of one pass share those 5 s, but each next batch of the same item has them anew, and a step that held its locks for 0.5 s or longer gives the pass as much of them back.
- A step that has kept its locks for 5 s is stopped. It stores nothing, and its loop tries again. The block index and the marking of stale excerpts then do half as much at a time. Two parts run to their end instead, and a hold over 5 s is counted: the close of a room that has begun, since it cannot be taken back, and the last batch of a block index once it holds only what no earlier batch may write, such as requirements and plan tasks. A last batch that an earlier one can shorten is stopped like any other, and the next try takes it in parts.
- A write that waits when a batch ends gets its turn before the next batch, also an edit that has to load its document first. In one process this holds also where two passes wait for the same document: when a step ends, the steps behind it take their places behind the writes that wait then. Where another process holds the lock, a batch goes only after it has found the lock free two times in a row, 10 to 30 ms apart.
- The new gauge `envoy_dispatch_background_last_hold_ended_again_timestamp_seconds` holds the time of the newest stop that was at least the third in a row for one document or issue, labelled with the step. The settlement of a document, which `main` stops at limits of its own since #21100, sets it too: from its third stop in a row on. An alert of the deployment repository reads the gauge. Its pull request is linked on the issue.
- The index of a document whose text differs from its newest version completes, where no save is due. It takes the version's own text. It changes neither the document nor its versions and asks. A block whose words neither the document nor the index holds has no row until the next version.
- The index of a document completes also while people and agents keep editing it. A batch that has to read the document under the lock is followed by one of twice its size, as long as it was at least half full and held the lock for less than 0.63 s. The log names a document each 20 times that an edit overtook its index.
- `envoy-dispatch migrate`, which opens parents of open issues again, tries 10 times, one second apart, where its step was stopped at the limit. If it still fails, its error names the issues. The step takes its locks through the function that `main` has for the locks of an issue's write since #21768.
- A turn that stood in the line for a lock and goes on to its next one now wakes each turn that may go because of that. `main` leaves that turn asleep until the next write or step ends.
- The log names each document that holds more than 1,200 blocks that the issue tree lists, and the guide for agents says to split a document before a change of more than 1,600 of them.

The step `meaning-vector-attach` has no limit, here as on `main`. `docs.drainCopiedBatch`, new with #11493, stays outside these steps: only the command `envoy-dispatch migrate` runs it, once in a release, and no process of the server starts it.

The steps of the search windows build on the batches of #20243. `main` had removed `store.LiftHold`, since nothing called it there. The last batch of a block index calls it, so this change keeps it, with its test. The close of a room goes on past the limit without it, because the ygo library ends a close although its context has ended.

`TestTwoObjectPassesAtOnceStateANodeAsOnePassDoes`, a test of `main`, waited until two passes stood in a lock of the database at once. A second pass now gives way outside the database first, so the test never went on. Each of its passes now has a pool of its own, as two processes have, and a short time to give way. The helper for that time needs the build tag `testhooks`, so the test's file has it now.

**Proven by:** runs in Jobs with a real Postgres. The head is `{HEAD}`. A run that names no commit is at `{TESTED}`. A run's name holds the first characters of its commit. {DELTA}
- The order of writes and batches, in run `{RUNORDER}`:
  - With two processes and four waiting writes, no write went after the next batch in 600 rounds. With one look at the free lock in place of two, a write did in 32 of 600. With 5 s for the whole pass, as the last head had it, three of the four writes did in each of 120 rounds (run `{RUNOLD}`).
  - `TestNoWriteOfAnotherProcessWaitsForTwoLaterBatches` (for the batches of one item), `TestTheWritesThatWaitWhenAStepEndsGoBeforeTheStepsBehindIt` and `TestAStepGoesOnceItFoundTheLockOfAnotherProcessFreeTwoTimesInARow` pass 240 times each. Each fails once its rule is taken out.
  - `TestEachWriteThatWaitsWhenAStepEndsGoesBeforeTheNextStepOfItsPass` holds the order for an edit that loads its document. It fails with the order of `main` (run `{RUNLOADS}`).
- The last batch (run `{RUNLAST}`, at `03dcc92e6353aad022da497d53b44cc310d15476`): one of plain blocks alone is stopped at the limit, and the next try takes it in parts. One of listed blocks alone is not stopped. Each test fails where the limit always comes off, never comes off, or the next try does not split.
- Links: `TestAPassNamesOnlyTheLinksWithoutANode` passes. It fails where the pass looks up every link, and where it looks up none (run `{RUNLOADS}`).
- {GROWS}
- {QUEUE}
- {MIGRATE}
- {DOCS}
- {REST}
- {API}
- `TestTheBootRepairReopensOnceTheTreeIsFree` failed at the last head, 20 of 20. `main` only tries the locks of a tree in a turn since #21315, and the test still waited for a try that stands in line. With its repair it passes 20 of 20 (run `20270102T000032Z-2d62648cb1c8-6eaa`).
- {CONTROL}
- {CLOSES}
- {LINKS}

**Not proven:**
- The check `c-lock-background` has no pass at this head yet. All its timed rows run at this head once the pull request is pushed, on a database with production's number of rows, and the numbers go on the issue. So far only row 5b ran there, at `246512bf34f11bb8c5cd831747a0cea70cf29f54` beside `main` at `0c6e1552b69586ae9292868d424eb6f96ba8ee7e`, on an AMD EPYC 9B14 with 82.0 million rows in `graph_tuples`, three runs each. The longest holds of the pass that indexes 1,900 paragraphs in place of 1,900 others:
  - 22,800 links, about twice as many as production's largest document has: 1.13, 1.16 and 0.93 s. `main`: 1.34, 1.23 and 1.18 s. The limit of the check is 2.5 s.
  - 98,800 links, the most that a document of that size can hold: 2.59, 1.52 and 1.72 s. `main`: 2.81, 2.07 and 2.35 s. The limit is R12's 5 s.
- In the first of those runs with 98,800 links, one read of `block_refs` took 1.87 s, where the batches before it needed about 0.1 s. `main` has the same at the same place. The table has two indexes that begin with the document, and Postgres may change to the one that is not in its cache yet. That is a guess.
- Writes that keep one issue busy for longer than 5 s without a pause do not hold a batch back for longer than that.
- A write can wait longer than one try of a step where its own last try found a lock busy, and a step between it and that lock waits for another write. It goes once that lock is free. `main` has this too, and letting the write pass the step did not make such waits fewer (12 of 160,000 plays each way).

## Contract change census

Two things change in the metrics. The label `step` of the four series `envoy_dispatch_background_*` gets 12 more values. A fifth series is new, the gauge `envoy_dispatch_background_last_hold_ended_again_timestamp_seconds`. The step `settlement` was in one of the four, the count of holds over 5 s. Its stops now also count in the two series of stopped steps. No existing series changes its name, and no route and no stored format changes.

- **Producer:** `store.Pool.InBackground`, with the list `store.BackgroundStepNames`. It refuses a step whose name is not in the list. `store.Pool.NoteStopped` counts the stops of a settlement.
- **Readers:** the alert of the deployment repository, which reads the gauge by `step` and names no value, and the text in `docs/site/src/content/docs/dispatch/running-dispatch.md`, which names `deploy-fan-out`, `stale-excerpts` and `stored-attribution`. Search: `git grep envoy_dispatch_background_` over this repository, and the same in the deployment repository at the head of the alert's pull request.
- **Order of the rollout:** any. The alert answers nothing until a server serves the gauge.
- **Two builds at once:** `reference_excerpt_backoff` keeps its columns. The new server sets `attempts` to 0 and brings `next_attempt_at` forward at its start, which the build before reads as a document that is due.

Checks: `dispatch results --issue INFRA-7364`, at head `{HEAD}`.
