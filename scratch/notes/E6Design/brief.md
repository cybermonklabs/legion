# E6: an agent's edit of an open document without a copy of it

For a builder who has not read the study. Go package paths are under `packages/envoy/internal/dispatch/`.
"Measured" = seen in a run. "Read" = read in the code. "Worked out" = neither.

**A page receives nothing of the edit before the commit.** The write is made inside ygo's `Doc.Speculate`: made and
taken back in memory at once, only to get the update out. The update goes into the open document after the commit, on
today's way (`Ledger.publish` -> `publishLiveWrite` -> `publishLiveUpdate`). Read: `Speculate` (`speculate.go` in ygo)
"always restores the original state, including on an error", and "no step fires observers, writes an update log or
commit note, or runs garbage collection". If the database refuses, the ledger drops the update
(`Ledger.release`), and the document never held it.

**Base:** `main` after two things are on it: the repair of R6 (`r6-brief.md`, beside this file), which E6 uses, and
E3e (branch `infra-7430/scratch-line-27` or its newest follower; I have not read E3e).

**E6 alone does not meet R1** (section 10). It needs E4b, E2b, E5 and three more cuts.

## 1. Two tests first (asked for by INFRA-7176)

1. **Nothing before the commit.** A page has the document open. Hold the database at the commit
   (`store.WithCommitCheck`, or a lock in the test's database). While it is held, the page's document, its state vector
   and the messages on its socket are those from before the edit. Let go: the edit arrives.
   Red if: the update is applied to the open document in the step.
2. **The database refuses while a person types.** Make the commit fail. Afterwards the document holds what the person
   typed and nothing of the agent's. Its encoded state equals, byte for byte, that of a twin document that got the same
   typing and no edit. A page that connects then receives that same state.
   Red if: a step is not taken back whole, or a refused write is published.

**Measured with both:** how long a typing page waits for the document's lock, at 100 KiB and 1 MiB (section 8).

## 2. What is built, and why this form

Today every edit of an open document copies it whole, edits the copy and sends the difference back.

| Measured, run 20270102T030818Z-9227c3d4e95e-019b | 100 KiB | 1 MiB |
|---|---|---|
| The copy | 2.69 MB, 2.6 to 3.3 ms | 27.55 MB, 37 to 47 ms |
| Reading the copy into a tree | 1.29 MB, 2.3 ms | 13.33 MB, 33 to 36 ms |
| The same write inside `Speculate` | 0.10 MB, 0.40 to 0.46 ms | 0.79 MB, 4.0 to 4.5 ms |

Two parts, in this order, each useful and testable alone:
- **Step 1: write on the open document itself.** The edit reads the tree from the open document and writes inside
  `Speculate`. No copy. Saves 2.7 MB at 100 KiB and 27.5 MB at 1 MiB.
- **Step 2: the open document keeps its tree.** The next edit reads only the blocks that changed since. Saves the
  13 to 15 MB of the tree at 1 MiB.

Forms I ruled out: a second document that is kept (1.98 times the heap, R2 allows 1.25); a tree held by a weak pointer
(whether it is there depends on the garbage collector); only a cheaper reading of the tree (6.5 MB left at best).

**The one principle for every odd case:** until `recordLiveOperation` has stored the update, the step has changed
nothing anywhere. So any case that the step does not serve is thrown away and started again on today's way, with a
copy. Nothing has to be undone.

## 3. Step 0: the comparison comes before the code

The same edit, once with a copy and once inside `Speculate`, must give the same update, byte for byte, and leave the
open document as it was. Seeds, on the branch `infra-7430/scratch-e6-design-1`:
- `zz_e6_design_test.go`: 25 of 25 replacements gave the same bytes, in five documents (measured).
- `zz_speculate_test.go`, `TestZZSpeculate`: random changes of every kind (words, marks, links, list items, rows,
  columns, kinds of blocks, blocks added and removed) through both ways, each through `View` and `Clone` as the server
  makes its copy, with about 45,000 changes of a page between them. **100,015 steps in 3,379 documents: the same bytes
  in every one, and after every step the document encodes as before and as a twin that never got a `Speculate`, with the
  same count of structs** (measured, run 20270102T054825Z-9227c3d4e95e-7f99).
Add: edits through `Service.ApplyOps` for each operation, questions, tables with anchors, block ids that the edit mints
(give both ways the same source of ids), the corpus in `pmdoc/testdata`.

## 4. Step 1: write on the open document

**New file `docs/live_step.go`.** It holds all of E6's logic; the other files get one call each.

```
type liveStep struct {
	point    roomPoint            // where the tree was read: cursor and position
	before   pmdoc.ValidDocument  // the tree as read
	rendered *pmdoc.RenderedDocument
	update   []byte
	edited   pmdoc.ValidDocument  // what UpdateEditedDocument answers
	vector   crdt.StateVector     // with the write in it
	inserted pmdoc.AuthoredText
	structs  int
}
```

1. **Read,** in `LoadBeforeLock` (`docs/preloaded_edit.go`), where `copyOpen` copies today: the tree under `live.View`
   together with the position. `treePoint` (`docs/flush.go`) does that already; the tree needs the marks of a reading of
   its own (`ReadUnshared`: which texts are not exact), so `pmdoc` gets that reading for a `View`.
2. **Bring it forward** under the database lock, where `catchUpOpen` stands today: read the blocks again that changed
   since. Today's `commitFollower` records the updates of these commits; the step needs only the touched top-level
   elements, which `note()` knows (`touch`, `docs/replica.go`).
3. **Plan** as today, outside the document's lock: `editTree`, `applyOperations`, `finishBatch`. They work on trees. They
   ask the database, so they may never run under the document's lock. `registerStampedAskBlocks` asks it too and runs
   inside the transaction today: move it out of the step.
4. **The step:** `live.Speculate(client, nil, fn)` with a client that the document does not hold. In `fn`:
   a. the position is still that of the tree, else `errRoomMoved`;
   b. each block that will be written reads back equal to the tree's block (section 6), else `errRoomMoved`;
   c. `pmdoc.UpdateEditedDocument(txn, fragment, before, runs, want, held)`, exactly today's call;
   d. take what later steps need: the authored runs (`AuthoredTextRuns`, only for the blocks written), the state vector.
   `crdt.WithEncodeStructCount` answers the number of structs for the limit.
5. **`errRoomMoved`:** bring the tree forward, plan again, step again, at most 3 times (the pattern of
   `transactWithinItemLimit`, `docs/growth.go`). Then today's copy. The block rule of R6 is not asked here: until the
   step, the edit simply takes the newest text.
6. **Go on as today:** judge, store the update (`recordLiveOperation`), version, commit, publish.

**What asks for the copy afterwards, and what it gets instead**

| Place (read) | Today | With a step |
|---|---|---|
| `liveOperation.change`, `watchMargin` (`mutation.go`, `growth.go`) | the copy's update and its marks | the step's update; an edit that touches the map of marks takes the copy |
| `needsDecodeCapCheck`, `refuseUndecodable` | counts and encodes the copy | the step's count; near the limit: the copy |
| `treeAfterWrite` | `write.edited` | the same |
| `captureWrite` (`version_captures.go`) | calls `forkLive` | must not: that would make the copy again. The tree and its rendering are on the write |
| `refuseLostWrite` | `standsIn` on the copy | R6's checks, which are stronger: they work from `write.updates` |
| What R6's checks compare (`recordLiveOperation`): item ids, each changed block as read and as written | the copy and the trees | the step notes the item ids inside `Speculate`; the blocks come from `before` and `edited` |
| `publishedRendering.forkVector` | the copy's vector | the step's vector |
| R6's wait for the next letter, in front of the document's queue | the copy is made there before the wait | the tree is read there before the wait; no copy |
| `newShadow` (`shadow.go`) | hands the copy on | nothing; it answers nil already for a write without a copy |
| `recordPublishedLoss` after the commit | reads the open document | the same |
| `docTree`, `joinRead` in the same transaction | the copy | the write's own tree |

The shadow measures a page's update that came between the read and the publish, on a document with the agent's edit.
After R6's repair the page's update lies in other blocks than the edit, so the measurement on the open document is the
same (worked out). Test it: a letter typed in another block during an edit is credited to the person, and makes a
version, as today.

**These take today's copy** (each throws the step away): a tree outside the schema or with blocks that need ids
(`BlockIDRepairCount`); updates that wait for others (`parks`); stored marks that must be placed (`placesOwed` says
`outside`); `HasTableAnchorMutation`; links of images that are dropped (`dropImageLinks`); the limit of items; a
rebuild; a write's second operation; uploads (`ReplaceText`), comment marks, answers, the settlement. Count them by
cause, so that production shows how often. If second operations are frequent, serve them later: nothing was committed
since the read -> `Speculate` with the write's own updates as `prior`; otherwise `forkFromTransaction`, which makes the
read point from the stored rows.

**Never pass the open document as `doc` into `mutate`.** Fallbacks in there write on it. The step gets a type of its own.

## 5. Step 2: the open document keeps its tree

**New file `docs/room_tree.go`, new file `pmdoc/kept.go`.**

- `roomRendering` (`docs/replica.go`) gets one field: a list of block nodes beside `r.blocks`, same order, same length,
  and the position that it is good for. A missing block (nil) has to be read.
- **Made at the load.** The room's load reads the whole tree today and throws it away (`docs/websocket.go`,
  `attempt.tree = treeOf(doc)`). Read it with `treeOfUnshared` and keep it: nobody shares the document yet. So the first
  edit of a room reads no whole tree either. R1's benchmark measures that edit.
- **Words are shared, not copied.** Go's strings cannot change, so a node whose text is one Yjs item can point to that
  item's string (`readUnsharedText` builds a new one today). That takes the words out of the tree's heap (section 7).
- **Kept up by `note()`**, which runs under the document's lock at every commit and already knows the touched blocks:
  `touch` gives the new list, so move the nodes with it and set each touched or new block to nil. No reading there.
  Where a publish is taken (`publishedOn`), take the nodes of the published tree instead.
- **Used by an edit:** under `View`, read the missing blocks into the list, then take a copy of the list (8 bytes for
  each block) with its position. An edit before the database lock does most of it, the one under the lock the rest.
- **Charged** to the room with `treeWeight` (`docs/read_cache.go`; within 7 to 11% of the measured heap) through
  `chargeKeptLocked`. `treeWeight` counts the words too; leave out those that are shared, since the document is charged
  for them already. That touches `docs/roomlimit.go` and `room_limit_heap_test.go`. INFRA-7364 owns these limits: tell
  them before the merge.
- **Nobody may write in a kept node.** Today each edit has a tree of its own. `stampAskBlockIDs` sets ids in place, but
  only where one is missing (read: `EnsureBlockIDsWith`), and such a tree takes the copy. The
  operations of a batch rely on it already: a top-level block whose node stayed the same is taken as unchanged and not
  checked again (read: `Edited`, `pmdoc/block_parts.go`), and `pmdoc/splice.go` copies what it changes (`cloneNode`). I
  have not read every operation. Test: after each kind of operation the kept tree equals a deep copy made before.

## 6. How a stale tree is made impossible

1. **One writer.** Only `note()` changes the list, in the same call that keeps `r.blocks`. Every commit passes it, under
   the document's lock.
2. **One number.** The list carries the position it is good for. `note()` sets it as its LAST act. At the use it must be
   equal to the room's position. A path that forgets to keep the list up leaves an old number, so the list is dropped
   and read anew, never used.
3. **In doubt it is dropped:** `touch` answers `stale`, `note()` panics, the schema moved, history was replaced.
4. **The step looks itself.** Inside `Speculate`: the live children are the same elements as `r.blocks` (a comparison of
   pointers), and every block that it writes reads back equal to the kept one.
5. **The rest of the version.** An unchanged block that were stale would put old text into the version, and point 4 does
   not read it. Therefore: in test builds every use of the list is compared with a whole reading (the hook
   `runCheckRendering` is called at the right places already), so all tests of the package check it. In production the
   settlement reads the whole document anyway: compare there, and on a difference log an error and drop the list.

## 7. The heap of the kept tree, and R2

R2: the room of a 57,600-element document, edited, holds at most 1.25 times the same room read and not edited.

| Document | Room, read | Kept tree, words copied | Share | Kept tree, words shared | Share |
|---|---|---|---|---|---|
| 100 KiB, 1,509 elements, 0.10 MB of words | 3.34 MB | 0.59 MB | 0.18 | 0.48 MB | 0.14 |
| 1 MiB, 15,601 elements, 0.99 MB of words | 32.37 MB | 6.08 MB | 0.19 | 5.01 MB | 0.16 |
| 1 MB in paragraphs of 550 bytes, 1,753 elements | 5.64 MB | 1.55 MB | 0.27 | 0.54 MB | 0.10 |
| 9,216 table cells, 21,089 elements, 0.28 MB of words | 36.94 MB | 5.84 MB | 0.16 | 5.55 MB | 0.15 |
| 11,000 short paragraphs, 11,001 elements, 0.55 MB of words | 22.60 MB | 4.05 MB | 0.18 | 3.35 MB | 0.15 |

Measured (runs 20270102T053013Z-9227c3d4e95e-ab06 and 20270102T054825Z-9227c3d4e95e-7f99). "Words shared" is a
stand-in: the same tree with every text pointing into one string that is there anyway. A text of several Yjs items
still needs a string of its own, so a document that was typed letter by letter lies between the two columns until Yjs
has merged the letters (worked out).

**Decision: the open document keeps its tree, and the words are shared with Yjs.** Then the room holds 1.10 to 1.16 times
what it holds without the tree, below R2's 1.25 in every row. With copied words the paragraphs of 550 bytes come to 1.27,
so sharing the words is part of step 2 and not a later gain. R2's own document (57,600 elements) is not among these five:
measure it in step 2's first test.

Two readings of R2, say both in the pull request: the tree is there from the load, so edited against not edited stays
about 1.0. Against today's room that is only read, each open document grows by the share above, so that many fewer
fit into the same memory.

If a document ever comes out above 1.25: keep its tree only while the room with it stays below that, and read the tree
under `View` for each edit otherwise (step 1's way).

## 8. How long a page waits

| Measured at 1 MiB | Under the document's lock |
|---|---|
| Today: the copy | 30 to 47 ms |
| Step 1: the tree under `View` | 20 to 35 ms, before the database lock |
| Step 1: the step | 3.7 to 5.4 ms; a document of 11,000 short paragraphs up to 6.4 ms |
| Step 2: the missing blocks | only what was typed since |

No single wait may be longer than today's copy. The tree of step 1 and the step are two waits. Test: a page that types
all the time; note the longest wait of its letters with and without an edit.

## 9. The cases

| Case | What happens |
|---|---|
| The document moved before the step | bring the tree forward and plan again, 3 times, then the copy |
| The document moved after the step | R6's repair: another block lands; the same block: the server makes the whole edit again, at most 3 s, then 503 |
| The write fails (rules, database, commit) | nothing to undo: the update is dropped |
| The step panics | `Speculate` takes back and lets the panic go on (read); `recoverMutation` catches it as today |
| The room has no kept tree | read it whole under `View`, keep it |
| A page types all the time | each edit reads the typed blocks only, and plans again only if the letter falls between its read and its step |
| The document is not open | today's way: a private document from the store, no copy to save |
| Another process holds the room | the same |
| The room closes during the edit | `residentRoomForWrite` answers nil: today's way |
| The room was loaded by an old schema | the tree is dropped, as the rendering is |

## 10. What R1 gets from it

Bytes for one edit at 1 MiB. The bound is 8.19 MB (4.40 MB at 100 KiB). Worked out from the profiles. A document of many
short blocks costs more: with 11,000 of them the write inside `Speculate` alone takes 3.1 MB and not 0.8 (measured).

| | MB |
|---|---|
| `main` today, measured over HTTP (E6Measure) | 70.7 |
| after E4b, E2b, E5 | 57 |
| and E6 step 1 | 31 |
| and E6 step 2 | 16 |
| and two of the three walks for block ids (`BlockIDRepairCount`, `stampAskBlockIDs`, `settleBatchTree`), 3.5; the newest version by its digest, 2.1; the text hashed in place, 2.1 | 8.5 |
| and E5 as a changed window | 6.3 |

**No part holds the last two lines yet.** The architect must give them to a part, or R1 is not met.

## 11. Tests and their faults

| Test | Fault that turns it red |
|---|---|
| The two of section 1 | see there |
| Same bytes with and without a copy, every operation and the corpus | another client, another order of writes in the step |
| The open document after 1,000 steps, and after steps that fail or panic in the middle: same encoded state, same heap, same elements in `r.blocks`, and the next letter is noted as a small change (`noteIncremental`) | a step that leaves split items or new elements behind |
| Bytes of one edit at 100 KiB and 1 MiB (R1's benchmark), and the count of copies is 0 | `captureWrite` asks for the copy |
| A page types between the read and the step: the edit lands on the newest text, and the version holds the letter | no check of the position in the step |
| A page types at each of 4 tries: the edit lands through the copy | the loop never ends, or answers an error |
| Each cause of section 4 takes the copy, and the result equals today's | a cause that the step serves wrongly |
| The kept tree equals a whole reading after every commit, in all tests of the package, and after a panic in `note()` | `note()` skips a touched block; the number is set first and not last |
| The kept tree is unchanged after each kind of operation | an operation writes in a shared node |
| Two edits at once in two documents, and an edit beside readers, with `-race` | the list is handed out without a copy |
| The heap of the five documents of section 7, edited and not edited | a second list is kept |
| A letter typed during the edit: credited to the person, in the next version | the missing shadow |
| The longest wait of a page's letter | planning inside the document's lock |
| The same with INFRA-8402's switch on and off | a call of Go's edit rules in the step |

Existing tests that must stay green unchanged: `TestACopyBroughtUpToDateIsTheCopyMadeNow`,
`TestAnEditBesideATypingPageKeepsItsCopyAndReadsOnlyTheTypedBlock` (its name changes with the copy),
`TestAnEditKeepsAPagesWriteBetweenItsLoadAndItsLock`, `TestRenderReuseAForeignCommitBetweenOperations`.

## 12. INFRA-8402

- The agreed condition (dispatch://INFRA-7176/comment/e4bb4cc9-ae51-4c83-9774-5597c3bf4562): the step takes what
  `UpdateEditedDocument` takes today, the blocks before, the runs and the blocks after. It calls neither Go's edit rules
  nor Go's reader or writer of Markdown. So it holds with their switch off and on.
- They can use: the step itself ("write these blocks"), until Yjs goes (INFRA-10504), and the kept tree as the blocks
  before.
- They change `docs/livewrite.go`, `docs/mutation.go` and `docs/edit_batches.go` too. Keep E6's lines there to one call
  each.

## 13. Files

- New: `docs/live_step.go`, `docs/room_tree.go`, `pmdoc/kept.go`, and their tests.
- One call each: `docs/edit_batches.go` (both forms of `applyOps`), `docs/mutation.go`, `docs/livewrite.go`,
  `docs/version_captures.go`, `docs/preloaded_edit.go`.
- Step 2 also: `docs/replica.go` (`note`), `docs/websocket.go` (the load), `docs/roomlimit.go`, `pmdoc/read.go`.
- `packages/envoy/ARCHITECTURE.md`, about lines 1318 to 1400, describes the copy and must change with each step.
- Others work in `docs/preloaded_edit.go` and `docs/livewrite.go` (E4b), `docs/lostedit.go`, `docs/stored_places.go`,
  `docs/edit_batches.go`, `pmdoc/authored.go` (E2b).

## 14. What I have not proven

- That a step which fails or panics in the middle leaves the document as it was. Read: `Speculate` promises it. Measured
  only for steps that end well (section 3).
- That no operation writes in a node of the tree it is given. Today's code relies on it (section 5), but I have not read
  every operation.
- That the room works as today without the shadow. Section 4 gives the argument, not a test.
- How often production takes each fallback.

## 15. Decided: the writer of words stays as it is

`updateYText` (`pmdoc/update.go`) writes everything from the first changed letter to the last one anew (`simpleDiff`).
E6 uses it unchanged. A finer writer, with one small change for each changed word, is not built (the architect, 2 January,
05:40Z). Measured (run 20270102T053013Z-9227c3d4e95e-ab06), every pair of places in a paragraph of 12 words; the page
changes OTHER words than the agent; the share that reads otherwise than one after the other:

| The agent | The page types a letter or a word, or removes a word | The page presses Enter |
|---|---|---|
| changes, adds, removes or makes bold ONE word | 0% (4 of 2,904 pairs: a space stays at the end) | 50% |
| changes TWO words in one edit | 33%; finer writer 0% | 67%, with both writers |
| changes every third word | 76%; finer writer 0% | 91%, with both writers |
| `retype`, or deletes the paragraph | 100%, with both writers | 100%, with both writers |

R6's block rule refuses all these pairs, so the finer writer would help only while the database commits. And it would not
make a rule of words safe: Enter, `retype` and deletion would still need the block rule.

**Size and time** (worked out; the only basis is E2: 1,708 lines with tests took about 21 hours from the decision to
`main`). Step 1 about 900 lines with tests, step 2 about 900. So about 11 hours each if they run like E2, one after the
other.
