# perf(dispatch): an open document keeps its tree while it is in use (INFRA-7430)

An agent's edit of an open document copied the document and then read the whole copy into a tree: 12.2 MB and 22 ms of
its load at 1 MiB, each time, though a change touches one block. An open document now keeps that tree. Each commit drops
the blocks that it touched, and the next edit or read takes the others as they stand.

- The tree begins with the first agent's edit, or with the first read that the stored version does not answer, and goes
  five minutes after the last of them. A document that a page only shows holds none.
- The answer of the last read of the blocks stays beside it, now without the path of every block, which was two thirds of
  it. `Service.BlockPath` finds a path in the tree.
- A block whose node does not say all that the document holds of it is never kept and is read each time.
- A settlement, which reads the whole document for itself, compares it with the kept nodes. Where one differs, it logs an
  error and drops the tree.

The load still copies the document: 27.6 MB at 1 MiB. That goes with the edit's write inside the open document, which
takes the same kept list.

## Evidence

FIGURES

## Tests

- After every commit of the generated edits (`TestRenderReuse*`) the kept tree is compared with the document, and every
  service of the package compares each edit's tree with a whole reading of its copy.
- `TestAnEditReadsTheDocumentsTreeOnceInFiveMinutes` is the check `c-tree-kept` for the load. R1's limit for the whole edit
  is logged and not compared, because the copy is still made.
- `TestTheRoomOfAnEditedDocumentHoldsAboutOneCopy` holds R2's two halves for four documents, in nine states each.
- `writeAsPage` let the test's own page hold the whole document that it got on connecting, which the heap tests counted as
  the server's.
