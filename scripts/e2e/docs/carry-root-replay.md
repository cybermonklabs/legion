# carry-root-replay.sh

- `carry-root-replay.sh`

  run by hand as a GitHub-hosted proof on a pushed branch, it builds, vets and lists the Go packages of ten frozen pull-request heads before and after the carry folds the five Go modules into the root module, and of the fold's three moves applied to the pinned base alone,
  and fails unless every before-and-after pair agrees as the rules below say, with a complete record of each command and its inputs

```sh
gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=carry-root-replay
CARRY_ROOT_REPLAY_EVIDENCE_DIR=<empty directory> bash scripts/e2e/carry-root-replay.sh   # the same, on a checkout of the branch
```

This is the Go half of the replay proof that each operation of `legion-carry` (`tools/moves/README.md`) passes before a move uses it.
The carry makes the moved trees: `module_merge` folds five Go modules into one, a patch changes `MODULE.bazel` and `BUILD.bazel`, and `bazel_format` formats the result with the checkout's native Gazelle.
This proof does not make them and does not run Bazel.
It takes the trees as public Git commits, compiles and vets each one fresh on the runner, and compares each result with the same command on the tree before the move.

## When it runs

The row of `.github/e2e-scripts.json` is `dispatch_only`, so only a dispatch of the branch runs it, never the `e2e` label or the nightly.
The proof reads the commit `HEAD:tools` of its checkout: the fixture it fetches is named by the first 12 hex characters of that tree, and the tools tree is the carry's own source.
A run on a commit whose `tools/` tree has no published fixture fails at once, naming the ref.
The job takes the row's 32 minutes, `ubuntu-24.04`, no worker image and no apt package.
It keeps no cache between runs: `actions/setup-go` runs with `cache: false`, and the job's Go build and module caches, under the runner's temporary directory, live for this run alone.
A run of one cohort costs at most $0.242 at the gross list prices of the two jobs it starts (`select` on arm64 for 10 minutes, `proof` on x64 for 32 minutes), and $0 billed while the repository is public.

## What a run needs

The fixture is one published branch, `<the prefix of lib/carry-root-replay.pins.json><first 12 hex of HEAD:tools>`, that the carry's producer pushed.
Its head is an index commit `F`.
`F`'s root tree is `P′`'s root tree without its `.github` entry, plus `manifest.json`.
Every other root entry is `P′`'s own entry, so the manifest is the only new blob `F` adds.
`F` holds no `.github/workflows`, so its push starts no workflow.
The rest of `P′`'s tree stays because the public leak check that guards pushes reads the combined diff of a commit against its parents, and a tree of `manifest.json` alone would differ from every parent at every path.
`F`'s first parent is the pinned base commit `P′`, a merge of the two pinned public commits `P0` and `main`.
Its other parents are the case commits, one for each slot that runs:

|slot|case commit|parents|
|:---|:---|:---|
|`H`, a pull request's head before the move|the pinned public head commit itself|none made|
|`Arm1`, the pre-move merge of `P′` and `H`|the `git merge-tree` result, which may hold conflict markers|`H`, `P′`|
|`T_s(H)`, the sequence's move applied to `H`|the carry's apply result, only when it exited 0|`H`|
|`Arm3_s`, `H` carried onto the moved `P′`|the carry's result tree, only when it exited 0|`H`, `P′`|
|`T_s(P′)`, the sequence's move applied to `P′` alone|the transformed `P′`|`P′`|

`s` is the sequence, 1 to 3: the fold, then the fold with a patch, then the fold with the patch and `bazel_format`.
Each case commit keeps the repository's own paths.
That is why the layout is a commit per case and not a tree per case under new paths: the public leak check that guards pushes counts a line as public only at the path where it is already public, and a copy under a new path is refused.
Every new commit has the author and committer `Replay fixture <replay-fixture@example.invalid>`, the date `2026-12-08T15:00:00Z` and a one-line message, so the same inputs always make the same commits.
A slot that does not run publishes no commit; it stays data in the manifest.

`manifest.json` lists the 83 slots of a cohort: 10 `H`, 10 `Arm1`, 30 `T_s(H)`, 30 `Arm3_s` and 3 `T_s(P′)`.
Each slot holds its identity and, for the ones that run, `commit_sha` and `tree`; each of the others holds the carry's refusal or its staged conflict, the pre-move control's conflicts, the native `git apply --3way` reference and the four R2 conditions, so the driver can judge the slot from the manifest alone.
The manifest also names the producer commit, the producer's `tools/` tree, the harness hash and the pins the driver holds.
It holds no Job name, bucket, host or build-machine path.

The program that makes the commits runs in a build Job at the producer commit and is not part of this repository.
What is fixed here is the format above, which the driver checks, so a fixture that does not match it fails the run before any command compiles.

## What a run does

1. It computes `HEAD:tools`, derives the ref, and fetches it anonymously from the pinned origin with depth 2: that holds `F`, `P′` and every case commit with its tree.

2. It checks the fixture: the first parent and its tree are the pins; `F`'s root entries are `P′`'s root entries less `.github`, each with `P′`'s mode, kind and object ID, plus `manifest.json` as a `100644` blob, and nothing else; the producer's `tools/` tree equals `HEAD:tools`; the manifest has exactly the 83 slots, each once; every run slot's `commit_sha` is a direct parent of `F` with the slot's `tree`; the parents after the first are exactly those commits; and each case commit's own parents are those of the table.

3. It recomputes each slot's class from the slot's own data, and fails when the manifest's `class` differs.

4. It records the toolchain once: the SHA-256 of `go` and of `compile`, `link`, `vet`, `asm` and `cgo`, the resolved `gcc`, `g++` and `ld` with their versions and hashes, the packages `gcc g++ binutils libc6-dev`, and the runner image's name and version.

5. It makes one detached worktree at `P′`, and for each case, in order, loads the case's tree into the index and the worktree with `git read-tree --reset -u`, without moving `HEAD`, and runs the commands below.
   The original-layout cases come first, then the root-layout cases one sequence at a time.

6. It judges the pairs and the coverage, and writes the verdict.
   Its exit status is 0 only when the cohort is complete and every judgement passes.

## The slot classes

A slot ends in exactly one class:

|class|which slots|what the driver requires|
|:---|:---|:---|
|run|`H`, `Arm1` and `T_s(P′)` always; `T_s(H)` and `Arm3_s` when the carry exited 0|its commands run|
|ordinary pre-move conflict|an `Arm3_s` whose carry exited 2|every staged path is a path the head's `Arm1` control conflicts at, with no more conflict blocks there|
|required patch conflict|a `T_s(H)` the patch refused, or an `Arm3_s` path that carries a patch conflict|all four conditions hold against the native `git apply --3way` reference: the head's edit overlaps a patch hunk; the conflict equals the reference's, block for block; the carry exited 2 with stages 1, 2 and 3 and markers with the branch on one side and the patch on the other; and every other path is as clean as in `Arm1`|

Anything else, such as an unexpected refusal, a staged conflict outside both rules, a missing control or reference record, or a slot the manifest calls one class and its data another, fails the cohort.
Not applicable is no waiver.

## The commands

Every case runs under one policy: `GOFLAGS=-p=4`, `GOTOOLCHAIN=local`, `GOENV=off`, `GOPROXY=https://proxy.golang.org|direct`, `GOSUMDB=sum.golang.org`, the job's one `GOCACHE` and `GOMODCACHE`, and Go's default `CGO_ENABLED` with the runner's `gcc`.
An original-layout case runs in `packages/envoy`, `packages/daemon`, `packages/envoy/infra`, `tools` and `scripts/nats-census`, each with the nearest `go.work` and `GOWORK=off` in the last; a root case runs in the root.
In each module directory it runs `go env -json`, `go list -deps -test` with module versions and sums, `go mod verify` and `go list -e -find`, and then `go build ./...` and `go vet ./...` for all modules.
Source-state brackets surround them: after the load, before the builds, between the builds and the vets, and after the vets, each holding `HEAD` (which must be `P′`), the case tree, `git status --porcelain=v1 --untracked-files=all` and the blob IDs of the selected `go.mod`, `go.sum`, `go.work` and `go.work.sum`.
A difference between two brackets fails the case with its diff.

A missing tool, an unreadable field, a failed fetch, a failed toolchain or module acquisition, or a record that cannot be written fails the run naming it.
None of them is ever an unchanged old failure, and a missing field never reads as equal.

## The comparisons

Two comparisons, never merged: each run `T_s(H)` against its `H`, and each run `Arm3_s` against its `Arm1`.
For each of `go build` and `go vet`, the aggregate exit and the full multiset of errors and warnings must match after the map's module-path and file-path rewrites.
`go: downloading` lines and blank lines are not diagnostics.
A command that failed before and fails the same way after is labelled `unchanged old failure` and is not a clean tree; a command that passed before still passes; a new failure, a failure that disappears and a changed diagnostic each fail the case.
The three `T_s(P′)` cases have no pair: each must build and vet clean.

Coverage is its own check.
Each root listing must name every package of the five folded modules of the tree it came from, after the same rewrites; `P′`'s own original-layout listing is the baseline of the `T_s(P′)` cases and is not a build case.
A package that the root listing omits, a failed listing and a package error each fail by name.

## Evidence

`CARRY_ROOT_REPLAY_EVIDENCE_DIR` holds the record, which the job uploads whether the run passes or fails:

|file|holds|
|:---|:---|
|`run.json`|the identity: the checkout's `HEAD`, the run and attempt, the fixture ref, `F`, the manifest's SHA-256, the producer commit, every case commit with its tree and parents|
|`manifest.json`|the manifest as fetched|
|`toolchain.json`, `setup.json`|the toolchain record and the setup commands|
|`cases/<slot>.json`|one case's full command records: argv, working directory, start, end, exit, complete stdout and stderr, the policy variables it ran under and its brackets|
|`results.json`, `comparisons.json`, `coverage.json`|each case's class, state and failure, each pair's judgement, and each listing's coverage|
|`timings.json`|each case's start, end and seconds, `df` and the cgroup memory figures, written after the case and before the next starts|
|`verdict.json`|whether the cohort is complete and whether it passes, with every failure|

A hard timeout, a lost runner or an out-of-memory kill uploads nothing past the last case written: missing evidence is no pass, and a partial observation is never a partial pass.
The run's own output is `output.log` beside them.
A verdict is final for its head: the proof refuses an evidence directory that already holds one.

## The test

`lib/carry-root-replay.test.ts` runs the real driver, from a copy placed under a temporary checkout, against a fixture it builds with plain git: an index commit over small Go modules, with case commits of the layout above.
It holds a passing cohort, and a fixture that breaks each rule above, one at a time, failing by name: an extra, missing or reordered parent, an extra, missing or changed root entry in `F`, a retained `.github` entry, a `manifest.json` that is not a `100644` blob, a case commit with the wrong parents, a tree that differs from the manifest, a wrong producer tools tree, an absent or unreachable ref, a duplicate or missing slot, an added conflict block, a refusal called not applicable, a false R2 condition, a missing provenance field, a changed diagnostic, an omitted package and a failed module acquisition read as an unchanged failure.
It needs `git`, `go`, a C compiler and the C++ compiler `g++`, which the driver records.
