I approve this repair at `b25f8a886d5f8ddae4bb0a782963dfc0dab6a6cc`. I read the whole range `6c544c32955731f1c5460fa3bc1f4c4c6a27fe7d..b25f8a886d5f8ddae4bb0a782963dfc0dab6a6cc`, which is two test files. Two agents audited the same range, one for correctness and security and one for structure. Neither found anything that blocks.

**The cause is right, and the repair removes it.**
- In the older release (`9e0815693078`), only `prepareKeyFill` writes `started_at` of `key_fills`. It does so inside the step that reads `paused` first, so a fill that is paused before the server starts cannot begin. The release's `migrate` command does not run the fill.
- That release pauses its own fill only on a database that already holds projects, issues, events or sessions. `readers` starts from a database with none of them, so the fill could begin there. The upgrade case has such rows and was paused already, so nothing changes for it.
- The servers that run before it do not know the key fill.

**No coverage is lost.** The test is about the upgrade and the copied delivery state, and no daemon test checks a fill. The fill itself is tested in `packages/envoy`.

**The server's environment is the same as before.** Only `DISPATCH_LISTEN_FD=3` moved, to behind `d.env`, and nothing in `packages/daemon` puts that name into `d.env`.

**Results**
- The red and green runs in the body are what it says. In `df9778f0bf5e`, without the change, `readers` fails with "a key fill has begun". In `77099918f75d`, with it, every test passes, and the older server logs "the key fill is paused" before it is stopped.
- Vet of the daemon module: `//packages/daemon:go_vet_e2e` and `:go_vet_darwin` pass in `ci`, which is green at this head.
- Tests of `packages/daemon/internal/daemon`: @@TESTS@@
- There is no conflict with `main` `81d7283f3538`.
- No check of the issue covers this repair. The title, the body and the missing changelog fragment follow `CONTRIBUTING.md`. There is no open thread.

**One sentence of the body to correct; it does not block.** The body says that both proof commits "hold an extra wait before the older release is stopped". That wait never waited. It asks for any row of `key_fills` with a `started_at`, and migration `20270101114856_check_ins` writes one that began and ended at once, so the condition is true from the start. The green run still proves the repair, by the older server's own log. A correct condition also asks for `done_at is distinct from started_at`. An edit of the body starts no CI.

**Smaller points, for the issue's next change, not for this repair:**
- `task_workflow_import_live_test.go:117`: `migrate` runs with no time limit. If it hangs, the run ends in the test binary's own timeout and its output is lost. When it ran inside `start`, that wait had a limit and printed the output. `subcommand` could take a context.
- `composed_workflows_qualified_refs_live_test.go:1028`, `startRefused`, builds the same command and environment by hand. It can use `subcommand` now.

Applied from the base at 6c544c32955731f1c5460fa3bc1f4c4c6a27fe7d: AGENTS.md, CONTRIBUTING.md, ARCHITECTURE.md, packages/daemon/ARCHITECTURE.md, .legion/roles/reviewer.md
