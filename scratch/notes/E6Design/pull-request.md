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

## Evidence

One document of prose, measured on one build machine (median of six; MB allocated):

| | 1 MiB, before | 1 MiB, now | 100 KiB, before | 100 KiB, now |
| --- | --- | --- | --- | --- |
| load of an agent's next edit | 41.1 MB, 53 ms (*) | 27.8 MB, 30 ms | 4.0 MB, 4 ms (*) | 2.7 MB, 3 ms |
| load of the first edit in five minutes | the same | 40.0 MB, 52 ms | the same | 3.9 MB, 4 ms |
| read of the blocks after a typed letter | 47.4 MB, 55 ms | 24.3 MB, 27 ms | 3.8 MB, 4 ms | 1.8 MB, 2 ms |
| the same read again | 0.8 MB, 0.4 ms | 0.8 MB, 0.4 ms | 0.08 MB, 0.2 ms | 0.08 MB, 0.2 ms |
| path of a block, after a read of the blocks | PATH | PATH | PATH | PATH |

(*) The copy and the whole reading of it, measured apart and added.

The first edit reads the tree while it holds the document's lock: 23 ms at 1 MiB, 1.6 ms at 100 KiB. A read of the blocks
already did that before this change.

Heap of the open 1 MiB document (57,600 elements), against the same document only read, 32.6 MB, which is 1.07 times one
decoded document:

| After | Times |
| --- | --- |
| a read of the blocks | 1.204 |
| a page's edit | 1.163 |
| an agent's edit | 1.162 |
| an agent's edit and a read of the blocks | 1.216 |

It is 1.191 at most for 9,200 table cells, and 1.31 for 11,000 paragraphs of 52 bytes (1.25 before). All of it goes five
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
- `writeAsPage` let the test's own page hold the whole document that it got on connecting, which the heap tests counted as
  the server's.
