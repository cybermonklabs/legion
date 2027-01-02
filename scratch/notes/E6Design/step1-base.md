# Step 1 (the edit writes inside the open document): who else is in its files

From the architect, 2 January, about 10:19Z. They join these into one named base when step 2 is green.

- `docs/mutation.go`: R6 (`infra-7430/scratch-same-words-6`, 973382a783c8, its round 6 runs); U2's second step
  (`infra-7430/scratch-u2-reads-10`, 1c79640923f2, may wait for step 1).
- `docs/preloaded_edit.go` and `docs/edit_batches.go`: the last walks (`infra-7430/scratch-last-walks-4`, 4715973dd5a2).
  On top of them E5, the changed window (`infra-7430/scratch-window-1`, 596cd28699d0), only `preloaded_edit.go`.
- `docs/edit_batches.go`: #23051 (`registerStampedAskBlocks`).
- Nobody starts anything new there without asking the architect.
- Order in the group: #22833 (1f3362f5ea6f), `PlacesRepair`, `SevenSeconds`, step 2 (mine). Later heads come in with a
  merge, not by rebasing what is pushed.

## Read in R6's branch (973382a783c8), for step 1

- `runLiveOperation` starts a record with `pmdoc.ReadBlocks(fork fragment, before)` and ends it with
  `recorded.With(fork fragment, before, after)`. Both walk the fragment's items. A step without a copy calls the first in
  the View where it reads the tree, and the second inside `Speculate`, after its write.
- `blockClash` compares the merged document with what the write wrote only `if write.fork != nil`, by reading the changed
  blocks of the COPY (`ClashMerged(merged, read, own)`). Without a copy that comparison would be left out without a word,
  and a word that a page deletes and brings back would pass. So step 1 must hand the written blocks over as nodes, and a
  test must do case l (delete "fox" and undo it) on the way without a copy.
  The nodes cannot simply be `after`'s: `ClashMerged` reads `own` anew on purpose. Read the changed blocks inside the
  step's `Speculate` and keep them in `WrittenBlocks`.
- `AwaitChange` stands before the queue and needs the block's Yjs item, not the copy. Nothing to change.
- `writeAttempts` runs the whole handler again: each run reads the kept tree again, which costs the typed block only.
