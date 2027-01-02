@@VERDICT@@ I read the whole diff, `5e07117fdeb6fa3aa6fe575d12889b1d29f92ed8..ee29c610563d0e031dcf7f2ea24f8c6972d6026e`, and the merge's own edits with `--remerge-diff`. Two agents audited it, one for correctness and security and one for structure.

**A launch is still refused when the route is gone**
- Dispatch's ETag is the SHA-256 of the exact bytes that it serves (`openapi_serve.go`, `load`). So two releases give one tag only if they serve one description, and a 304 always means the description that the daemon read.
- The daemon stores a tag only after it found the route in that description. A description without the route refuses the launch and stores nothing, each time.
- Two servers of different releases in turn: the older one does not know the tag, sends its whole description, and the launch is refused. The new test covers this order and the way back.
- A 304 without a stored tag is still an error, and so is every other status.
- Dispatch sends no 304 to a caller whose credential it cannot resolve (`CallerAllowsNotModified`). Such a launch reads the whole description, as before.
- The stored tag is one atomic pointer, and each tag in it stood for a description with the route. So launches at the same time cannot mislead one another.

**The gap that the body names**
@@SCRATCH@@

**The wait test**
@@WAIT@@

**The repository's four terms for an approval**
1. @@FINDINGS@@
2. No conflict with `main` at `973174ffebd874bce6b9adbcf180f85b7db4eb02`.
3. @@VET@@
4. @@TESTS@@

@@SMALLER@@

Applied from the base at 973174ffebd874bce6b9adbcf180f85b7db4eb02: AGENTS.md, CONTRIBUTING.md, packages/daemon/ARCHITECTURE.md, .legion/roles/reviewer.md
