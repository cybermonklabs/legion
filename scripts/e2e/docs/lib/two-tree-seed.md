# lib/two-tree-seed.go.txt

The source of the program that seeds the late-completion fixture in the store of an older release.
`two_tree_build` (in [the build helper](two-tree-completion.md)) copies the base template and the native adapter selected for the release commit into its archived tree as `packages/daemon/cmd/two-tree-seed/main.go` and `native.go`.
It builds them with that release's own Go module, so the fixture uses the release's own store, record, workflow and pause APIs, never H's migrations or claim-row reader.
Both templates use a `.txt` suffix so that H's own module build does not compile them.
A release commit the helper lists by name takes its own adapter.
Any other commit takes adapter 324 below daemon API contract 358 and adapter 358 from that contract on, by the number `scripts/daemon-contract.sh` reads from that commit.
A commit with no such number fails the run with `release-owned-seed-prerequisite`, naming the commit.
The helper reads the selected source's `workflow.New` declaration: its three-argument form keeps the common template unchanged.
Its four-argument `CoreDoor` form needs `workflowtest.Core`, since the constructor calls that adapter immediately; the helper adds that import and argument before hashing the generated source.
The core takes the fact lock, which requires a connection counted in the facts class.
For that form, the helper imports `platform/pg` and starts the seed transaction with `pg.InClass(ctx, pg.ClassFacts)` before hashing the generated source.
Any other constructor signature fails with `release-owned-seed-prerequisite` rather than selecting an incompatible seed.

The program reads one private JSON input file that the driver writes and removes:
the database, the project, the issue and its title, head, rank, pull request number and last Dispatch sequence,
and the unrelated issue with its sequence.
It writes the issue in implementing with its open, mergeable, clean pull request,
the unrelated issue in implementing, the issue's admission slot and its workflow-owned tree lifecycle.
The native adapter writes each issue and the release's own default plan, and uses its run-start API where one exists.
Below contract 358 it writes each issue through the store's `PutIssue`.
From contract 358 the store has no `PutIssue`, so adapter 358 writes each issue through `recordtest.SeedAt`, which stands it at its phase through the plan rows and runs that the release reads where an issue stands from; at implementing that seed writes the release's default plan.
Releases below contract 312 keep their native retro-before-merge ordering; newer releases keep their retro beside the merge.
The release's `workflow.Engine.StartArchitect` queues the root architect's ordinary admission start,
then `StartPromotedWorker` queues the implementer's existing work in the same transaction.
The architect stays on real OMP in both host modes; only the implementer, tester, reviewer and merger use the selected backend.
The architect calls the real plugin's `sign_off`, which starts the selected backend's merger through the normal workflow.
The seed writes no claim and no boot token: the daemon launches each pane and mints its credentials.
Before the first daemon starts, the seed creates the real initial project pause through its release's `Store.Pause` and `pause.StopRow`.
The selected daemon loads that pause, probes its own plugins and resumes through its own operator HTTP route after the declared launch plugins are selected.

The build records the base and adapter paths and their individual SHA-256 hashes in `seedSources`, their concatenated source hash as `seed-source`, and the built binary's hash as `seed-binary` in `build.json`.
A release whose module cannot build the program fails the run with `release-owned-seed-prerequisite`, naming the ref, and the compiler output is above that line.
The row stays unproven; the driver has no H-schema fallback.
