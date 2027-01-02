# The open document keeps its tree (E6 step 2): figures and state, 2 January 2027, 07:25Z

Branch `infra-7430/scratch-kept-tree-1`, head a93ee038862cb1775e11a420791907de3e603135, based on
`infra-7430/scratch-line-32` (6b1d9fbd1a7f). Work in progress, commits named WIP. It compiles. It is NOT green:
see "Open".

## Heap of an open document (measured)

Run 20270102T070837Z-a93ee038862c-aaf1, test `TestTheRoomOfAnEditedDocumentHoldsAboutOneCopy`. Heap after a
collection, less what the process holds with no document open. "Without" is the same room at the same moment after
its tree is dropped, so it is what main holds (worked out: nothing else of the change stays in the room but one
pointer for each block). MB is 10^6 bytes. R2 compares with the room only read and without a tree.

R2's document: `proseMarkdown(1 MiB)`, 1,048,360 bytes, 57,600 elements.

| Room | with tree, MB | against the room only read | without tree, MB | against the room only read |
| --- | --- | --- | --- | --- |
| loaded | 37.70 | 1.155 | 32.63 | 1 |
| after an agent's edit | 37.60 | 1.152 | 32.63 | 1.000 |
| after a second agent's edit | 37.61 | 1.152 | 32.63 | 1.000 |
| after a page's edit | 41.07 | 1.259 | 36.05 | 1.105 |
| after a page's and an agent's edit | 41.02 | 1.257 | 36.05 | 1.105 |
| and after a read of its blocks | 47.75 | 1.463 | 42.78 | 1.311 |

One decoded document (the stored state decoded, no options of a room) is 30.54 MB. The room only read is 1.069 of it
without a tree and 1.234 with one. The 1.275 of the first run came from a clone as the measure; a clone is smaller
(25.60 MB).

The other documents, against the room only read, with tree / without:

| Document | loaded | agent's edit | page's edit | page's and agent's | and blocks read | room only read against one decoded |
| --- | --- | --- | --- | --- | --- | --- |
| 100 KiB of prose | 1.147 / 1 | 1.196 / 1.016 | 1.308 / 1.139 | 1.344 / 1.124 | 1.439 / 1.294 | 1.154 |
| 1 MB in paragraphs of 550 bytes | 1.109 / 1 | 1.547 / 1.434 | 1.783 / 1.690 | 1.775 / 1.683 | 1.901 / 1.808 | 1.355 |
| 9,200 cells of tables | 1.153 / 1 | 1.145 / 1.001 | 1.227 / 1.075 | 1.218 / 1.075 | 1.450 / 1.299 | 1.008 |
| 11,000 short paragraphs | 1.144 / 1 | 1.143 / 1.003 | 1.266 / 1.124 | 1.264 / 1.124 | 1.466 / 1.326 | 1.146 |

So, without any tree (main, worked out from the "without" column):
- a page's edit and a read of the blocks together pass 1.25 on every document;
- 1 MB in paragraphs of 550 bytes passes it after the first agent's edit: 2.43 MB more, then 1.43 MB more at a page's edit;
- that document also holds more than its charge: 9.45 MB against 8.39 MB (the charge less the tree's weight).

Runs 20270102T064835Z-b828e7fb8e56-6aa2 and 20270102T070004Z-4a0fc3606d8c-76c8 gave the same heap for "with tree".

## Open

- The tests of `room_tree_test.go` (step `tree` of each kit) started at about 07:01Z and had printed nothing at 07:21Z.
  Probably one of them waits for ever. The test binary's own limit is 20 minutes; its goroutine dump is then in
  `tree.log` of the run's artifacts. Not explained yet.
- So `reuse`, `ALLOC`, both whole packages and the ten faults have not run. Nothing is proven about them.
- The bytes and the time of an edit's load, first and second, are not measured.
- gazelle has not run; `BUILD.bazel` is edited by hand. The commits are not squashed.

## The architect's four points, to build after the pod's move

1. A room that is only read holds no tree: take `rendering.keepTree(doc)` out of `docs/websocket.go`; `keptTree()` in
   `copyOpen` builds it at the first agent's edit already. Drop it with the settlement after which nothing is pending
   (`docs/flush.go`, `treePoint`), or after some minutes with no agent's edit.
2. While the tree stands, a read of the blocks is answered from it and the room keeps no second answer
   (`docs/resident_read.go`).
3. Find the 3.4 MB after a page's edit. They are there without the tree too.
4. Measure the first edit of an open document by itself beside the second, bytes and time. R1 allows 8.19 MB at 1 MiB.

## Files

`kit1`, `kit2`, `kit3` (run.sh, steps.sh), `run-kit.sh` and `pack.sh`: how the runs were made.
Results: `gs://theorem-build-io-us-central1/results/legion/<run id>/artifacts.tar.gz`, written when a run ends.
