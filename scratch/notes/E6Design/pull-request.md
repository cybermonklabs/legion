# perf(dispatch): an open document keeps its tree while it is in use (INFRA-7430)

An agent's edit of an open document copied the document and then read the whole copy into a tree: 12.2 MB and 22 ms of
its load at 1 MiB, each time, though a change touches one block. An open document now keeps that tree. Each commit drops
the blocks that it touched, and the next edit or read takes the others as they stand.

- The tree begins with the first agent's edit, or with the first read that the stored version does not answer, and goes
  five minutes after the last of them. A document that a page only shows holds none.
- The answer of the last read of the blocks stays beside it, now without the path of every block, which was two thirds of
  it. In its place it holds an index, 16 bytes for each block, by which `Service.BlockPath` finds a path in the tree and
  reads only the nodes on it (`pmdoc.BlockIndex`).
- A block whose node does not say all that the document holds of it is never kept and is read each time.
- A settlement, which reads the whole document for itself, compares it with the kept nodes. Where one differs, it logs an
  error and drops the tree.

The load still copies the document: 27.6 MB at 1 MiB. That goes with the edit's write inside the open document, which
takes the same kept list.

It stands on the part after which an edit no longer reads the whole text back for each change. Both keep what they know of an open document in one
place, `roomRendering` (`docs/replica.go`), and only its commit note changes it, under the document's lock: a typed letter
takes away that part's mark that the text reads back, and the node of that block here. They meet in `copyOpen`: the edit's
tree comes from the kept nodes, and where the mark is missing, the text is compared with that tree.

Charged memory: an edit drops the kept answer of the blocks as before, but the tree stays charged to the room until five
minutes after its last use.

## Evidence

One document of prose, measured on one build machine (medians; MB allocated):

| | 1 MiB, before | 1 MiB, now | 100 KiB, before | 100 KiB, now |
| --- | --- | --- | --- | --- |
| load of an agent's next edit | 40.9 MB, 61 ms (*) | 27.8 MB, 32 ms | 4.0 MB, 4 ms (*) | 2.7 MB, 3 ms |
| load of the first edit in five minutes | the same | 40.0 MB, 54 ms | the same | 3.9 MB, 4 ms |
| read of the blocks after a typed letter | 47.4 MB, 55 ms (**) | 25.5 MB, 31 ms | 3.8 MB, 4 ms (**) | 1.9 MB, 2 ms |
| the same read again | 0.8 MB, 0.4 ms (**) | 0.8 MB, 0.4 ms | 0.08 MB, 0.2 ms (**) | 0.08 MB, 0.2 ms |
| path of the last block, after a read of the blocks | not measured (***) | 0.001 MB, 0.3 ms | not measured (***) | 0.001 MB, 0.1 ms |

(*) The copy and the whole reading of it, measured apart and added. (**) Measured in another run. (***) A lookup among
the kept paths of all blocks.

The first edit reads the tree while it holds the document's lock: 24 ms at 1 MiB, 1.4 ms at 100 KiB. A read of the blocks
already did that before this change. To take the kept nodes costs 0.02 ms at 1 MiB.

Heap of the open 1 MiB document (57,600 elements), against the same document only read, 32.7 MB, which is 1.075 times one
decoded document:

| After | Times |
| --- | --- |
| a read of the blocks | 1.211 |
| a page's edit | 1.163 |
| an agent's edit | 1.161 |
| an agent's edit and a read of the blocks | 1.223 |

It is 1.201 at most for 9,200 table cells. Two documents that R2 does not name come out above 1.25 after an edit and a read
of the blocks: 11,000 paragraphs of 52 bytes at 1.318 (1.251 before), and 100 KiB of prose at 1.257. All of it goes five
minutes after the last use.

## Tests

- After every commit of the generated edits (`TestRenderReuse*`) the kept tree is compared with the document, and every
  service of the package compares each edit's tree with a whole reading of its copy.
- `TestAnEditReadsTheDocumentsTreeOnceInFiveMinutes` is the check `c-tree-kept` for the load. R1's limit for the whole edit
  is logged and not compared, because the copy is still made.
- `TestTheRoomOfAnEditedDocumentHoldsAboutOneCopy` holds R2's two halves for R2's document, and a wider limit for two that
  R2 does not name. Both tests run without the race detector, in a target of their own: `docs_norace_kept_tree_test`.
- `TestThePathOfABlockReadsOnlyTheNodesOnIt` asks for the first, a middle and the last block's path in a tree that holds only
  the nodes on that path, after a read of the blocks, after an agent's edit and after a typed letter.
- Each part of the change was taken out or broken once, 27 faults in all, and each turned a test red.
- `writeAsPage` let the test's own page hold the whole document that it got on connecting, which the heap tests counted as
  the server's.
