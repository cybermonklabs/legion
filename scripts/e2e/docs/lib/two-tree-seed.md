# lib/two-tree-seed.go.txt

The source of the program that seeds the late-completion fixture in the store of an older release.
`two_tree_build` (in [the build helper](two-tree-completion.md)) copies it into the archived tree of a server or plugins ref as `packages/daemon/cmd/two-tree-seed/main.go`
and builds it with that release's own Go module,
so the fixture uses only that release's `store.Migrate`, `record` and `workflow` APIs and never H's migrations.
It is a `.txt` file so that H's own module build does not compile it.

The program reads one private JSON input file that the driver writes and removes:
the database, the project, the issue and its title, head, rank, pull request number and last Dispatch sequence,
and the unrelated issue with its sequence.
It writes the issue in implementing with its open, mergeable, clean pull request,
the unrelated issue in implementing, the issue's admission slot and its workflow-owned tree lifecycle.
It also writes the start of the issue's run, as the move out of admitted would, so the run walks the retro beside the merge:
the architect's `sign_off` moves the issue into merging, not into retro.
The release's `workflow.Engine.StartArchitect` queues the root architect's ordinary admission start,
then `StartPromotedWorker` queues the implementer's existing work in the same transaction.
The architect stays on real OMP in both host modes; only the implementer, tester, reviewer and merger use the selected backend.
The architect calls the real plugin's `sign_off`, which starts the selected backend's merger through the normal workflow.
The seed writes no claim and no boot token: the daemon launches each pane and mints its credentials.

The build records the template's sha256 as `seed-source` and the built binary's sha256 as `seed-binary` in `build.json`.
A release whose module cannot build the program fails the run with `release-owned-seed-prerequisite`, naming the ref, and the compiler output is above that line.
The row stays unproven; the driver has no H-schema fallback.
