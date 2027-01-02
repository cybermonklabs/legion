# C1 in parts: rules for every part

Context: INFRA-7303 (Dispatch's advisory-lock registry). C1 is the large change whose last head is `69f4fab46138f22b29b7d549bd447a6bdc05c1e0` (scratch branch `legion/INFRA-7303-scratch-c1port`). Its merge base with main is `da4da2593a4c668114903b77f3183f1417cb8bbf`. The architect decided that C1 lands in parts (dispatch://INFRA-7303/comment/52881733-2fe4-4ad5-a35c-8c372e0c7cdb). The cut is dispatch://INFRA-7303/comment/1cbba2d6-a0e6-4fda-9883-f8b423f0455d; read it with `dispatch read`. Since then: G (api callers) and H (fence) are one part, which goes last but one; C, D, E and F are built side by side now.

Part A, the registry, is pull request #21534 on `legion/INFRA-7303-c1-registry`, head `e6521094d9f7b405c169e26ae884540687226df8` (main `a7841229` plus the registry). It is approved once and waits for the merge train. Part B (#21790) and #20954 are on main.

## Where you work
- Your worktree is already made, from the shared full clone `/legion/scratch/tmp/infra7303-full.git`, on your part's branch, at part A's head `e6521094`. Work only there, and give every command its absolute path. Never touch `$LEGION_WORKSPACE` or another part's worktree.
- You build on part A's head because part A has not landed yet. The train squashes a pull request, so when #21534 lands I tell you, and you move your commits onto the new main with `git rebase --onto <main sha> <part A head you built on>`, resolve, and check again. If part A changes before it lands, I tell you its new head and you rebase onto it the same way.

## How a part is built
- Bring in C1's change for your part's paths as a patch: `git -C <worktree> diff da4da2593a4c 69f4fab46138 -- <paths> | git -C <worktree> apply -3`. Never copy C1's files over: main changed many of them after `da4da259` (among them #21096 and #20941 in the turn queue, #21617's multi-key statements under `testhooks`, #21768 in boardrank and the create and board-move order, #22085, #22149's split of `store/pool.go` into `pool_apart.go`, `pool_budget.go`, `pool_github_graphql.go`, `pool_health.go`, `pool_leases.go` and `pool_stats.go`). Keep main's changes and put C1's change on top. List each conflict and how you resolved it.
- Registry rows, constructors and statement texts that only your part's callers use are not in part A. Port them from C1's `store/advisorystore` at `69f4fab4` into part A's layout: part A splits the rows by subject into files of their own, and every production file of `advisorystore` stays at or under 1,000 lines. The list of names in your brief is where to start, not the whole list: a build break tells you the rest.
- Every key, mode, scope and lock order stays exactly as C1 has it. Old and new calls serve together during the rollout, so do not change a name another part's callers or main's still use.
- The part compiles alone, in the untagged and the `testhooks` build of `./internal/dispatch/...` and `./cmd/...`, and `go vet -tags testhooks` passes on each package it changes.
- A file, a hunk or a name that does not compile in your part without another part's change moves to that part. Tell me each one.

## Checks
- Local builds, vet and tests go one at a time through `flock /legion/scratch/tmp/infra7303-build.lock <command>`, with `GOMAXPROCS=2 GOFLAGS=-p=2`, because four workers share this pod (16 GB, 2 CPUs). A whole package test, and every test that needs Postgres, runs on the build cluster, not here. Tell any subagent the same.
- Bazel in the pod: `bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m test --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048 //label`, under the flock, then `bazel --output_user_root="$TMPDIR/bazel" shutdown`. Run Gazelle (`bazel run //:gazelle`) the same way and commit the BUILD files it writes.
- The build cluster: `"$LEGION_REMOTE_TEST" --ref <full 40-hex sha> --bazel <label> [--bazel <label> ...] --out <log>`, with `--test-arg '-test.run=...'` to filter. The commit must be on GitHub first (see Push). Use the full sha; a short ref exits 64. One Job of yours at a time. A Job that ran out of time or fails on a case your part does not reach: run that target at part A's head too, side by side, before you call it yours or main's.
- At your head: `//packages/envoy/checks/dead-code:unused_test` and `//packages/envoy/checks/dead-code:deadcode_test`, `//:gazelle_test`, `//packages/envoy/internal/dispatch/store/advisorystore:advisorystore_test`, `//packages/envoy/internal/dispatch/store:store_generated_sql_test`, the test targets of every package your part changes, and your brief's own list.
- The registry search, `/legion/scratch/tmp/regsearch/run.sh <worktree>`, under the flock: no CALL line may remain in your part's files. Lines in files of other parts are theirs; report the count.
- The keyed-write check: `TestEveryKeyedWriteLandsOnceThroughARetry1..48` in `packages/envoy/internal/dispatch/api/tests/routes/keyed_write_walk_test.go` (the older static guard, `api/keyed_write_guard_test.go`, was deleted by #12786). `api/tests/parts.bzl` runs them as 24 targets of their own, `//packages/envoy/internal/dispatch/api/tests/routes:keyed_writes_1_test` .. `keyed_writes_24_test` (list in `/legion/scratch/tmp/keyed-walk-labels.txt`); a routes shard does not hold them. Run all 24 with no filter in one Job at your head when your part changes a function that a keyed write route reaches. If your part reaches no keyed route, say so with the search that shows it.

## Push
- Pushes go one at a time across all workers, because the pod's leak check doubles its memory: `flock /legion/scratch/tmp/infra7303-push.lock sh -c 'git -C /legion/scratch/tmp/infra7303-full.git fetch -q https://github.com/cybermonklabs/legion.git +refs/heads/main:refs/remotes/origin/main && git -C <worktree> push https://github.com/cybermonklabs/legion.git HEAD:refs/heads/<branch>'`, up to three tries. Time it. If the leak check refuses, stop and send me its whole output.
- Before part A lands you push only to `legion/INFRA-7303-c1-<part>-scratch`, for build-cluster runs. Never push your part's real branch, and open no pull request: I do both once you are rebased on the main that holds part A. Delete your scratch branch when I say.
- This pod and its disk are replaced today between 09:00 and 12:00Z; what is only on disk is lost, the worktree and the full clone included. So commit and push your scratch branch at each point where the work builds, and by 07:30Z at the latest, even unfinished (a commit whose message says so), then again before you reply. The body file is lost with the disk too, so put its whole text in your reply.

## Pull request body
Write the body into `/legion/scratch/tmp/c1-<part>-body.md`: follow `.github/pull_request_template.md` and `CONTRIBUTING.md`, then the lines Outcome, Why, Change, Proven by, Not proven, and a `Checks:` line naming `dispatch results --issue INFRA-7303` and the full head sha. Name every file C1 moved into or out of this part, and every name moved to a later part. Add the changelog fragment `CONTRIBUTING.md` asks for (package `envoy`, issue INFRA-7303).
Commit trailers: `Legion-Role: implementer` and `Omp-Session: 01a26179-fba5-75b7-8d87-f8a5fb0d1362`. Commit as `legion-implementer[bot] <343353655+legion-implementer[bot]@users.noreply.github.com>`.
Do not mark anything ready, do not link on Dispatch and do not message other agents. I do those.

## Comments
Do not add comments except documentation comments on exported names and tool directives. A comment says why, when the code cannot show it; it never restates the code, narrates the change, records history or quotes an issue. Keep C1's doc comments where they are true, and delete any line of yours that breaks this rule.

## Skills and guides
Read `skill://legion-fast-feedback`, `packages/envoy/AGENTS.md`, `packages/envoy/internal/dispatch/store/advisorystore/README.md`, `packages/envoy/ARCHITECTURE.md` (the store and advisory-lock sections) and `docs/testing.md` before your first edit.

## CI
If your assignment needs CI status, read the assigned head's checks once. Report running checks as running. Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep` around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.

## Reply
Stop and reply when your part is built, checked and pushed to its scratch branch. Give the head, each command and run id with its result, each conflict and its resolution, every file, hunk or name you moved to another part and which, and anything you are unsure of.
