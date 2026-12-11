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
Its head is an index commit `F`, reached by fast-forward updates `S0`, `S1`, …, `Sk`, then `F` on that one ref.
Every stage has exactly `P′`'s root tree without `.github`, and no manifest.
`F` has the same root entries plus `manifest.json` as a `100644` blob.
Every retained entry keeps `P′`'s mode, kind and object ID.
Neither a stage nor `F` holds `.github/workflows`, so publishing them starts no workflow.
The rest of `P′`'s tree stays at its original paths for the public leak check.
`P′` is a merge of the two pinned public commits `P0` and `main`.
`S0` has only `P′` as parent and introduces no case.
Each later stage has the previous stage as first parent and a nonempty batch of case commits as its remaining parents, sorted by slot ID, with at most 25 parents in total.
The producer's measured layout puts all `H` and `Arm1` run slots in `S1` and one module-fold case commit (`T_s(H)`, `Arm3_s`, or `T_s(P′)`) in each later stage in slot-ID order, making 52 stages including `S0` for the ten-head cohort.
The driver does not require that grouping: it accepts any chain that meets the structural rules here, and checks no head boundary.
`F` has exactly two parents, `[P′, Sk]`, so its first parent remains the pinned base and its publication fast-forwards `Sk`.
A parent cap alone does not prove that a batch's publication checks fit their time limit; each batch needs measured timing.
The case commits retain these arm-specific parents:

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
Every new case, stage and index commit has the author and committer `Replay fixture <replay-fixture@example.invalid>` and the date `2026-12-08T15:00:00Z`, so the same inputs always make the same commits.
Stage `Si` has message `Replay fixture stage <i> for producer tools tree <12hex>` and depends only on its tree, parents and fixed metadata, never on the manifest.
A slot that does not run publishes no commit and has no `stage_commit`; it stays data in the manifest.

`manifest.json` lists the 83 slots of a cohort: 10 `H`, 10 `Arm1`, 30 `T_s(H)`, 30 `Arm3_s` and 3 `T_s(P′)`.
Each run slot holds its identity, `commit_sha`, `tree` and `stage_commit`, the stage of which its case commit is a direct parent.
The top-level `chain` lists the stage commits newest first, `[Sk, …, S0]`.
Every run case occurs exactly once across the stage batches and assignments, with no extra case parent.
Each non-run slot holds the carry's refusal or its staged conflict, the pre-move control's conflicts, the native `git apply --3way` reference and the four R2 conditions, so the driver can judge the slot from the manifest alone.
The manifest also names the producer commit, the producer's `tools/` tree, the harness hash and the pins the driver holds.
It holds no Job name, bucket, host or build-machine path.

The program that makes the commits runs in a build Job at the producer commit and is not part of this repository.
What is fixed here is the format above, which the driver checks, so a fixture that does not match it fails the run before any command compiles.

## What a run does

1. It computes `HEAD:tools`, derives the ref, and fetches `F` anonymously from the pinned origin with `--depth=1`.
   It reads the manifest, checks the producer's tools tree against `HEAD:tools`, and requires a nonempty list of unique stage IDs.
   The list cannot have more entries than the run slots plus `S0`, because every later stage must introduce at least one case.
   It then fetches that same exact `F` commit, not the moving ref, with `--depth=len(chain)+3`.
   This holds the complete chain, `P′`, and every case commit and tree.

2. It checks the fixture: `F` has exactly `[P′, chain[0]]` as parents and `P′` has the pinned tree.
   `F`'s root entries are `P′`'s root entries less `.github`, each with `P′`'s mode, kind and object ID, plus `manifest.json` as a `100644` blob, and nothing else.
   Only then does it read the stages, all of them through one `git cat-file --batch`, and every stage has exactly the same root without the manifest; a tree ID names one tree, so each distinct stage tree is listed once.
   Every run slot's `stage_commit` belongs to the chain and directly parents its `commit_sha`, which it checks from the stages alone before it reads the case commits through one more `git cat-file --batch`.
   Each batch read frames every object by its declared size in bytes and keeps every parent header, a duplicate included.
   Every stage has at most 25 parents.
   `S0` has only `P′` as parent; each later stage links to its predecessor as first parent and introduces a nonempty case batch.
   The manifest has exactly the 83 slots, each once, and no case commit twice.
   Each stage's remaining parents equal exactly its assigned cases in slot-ID order, with no missing, duplicate or extra case or assignment.
   Each case commit's tree equals the slot's `tree`, and its own parents follow the table above.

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

An ordinary modify/delete conflict may lack stage 2 or 3; the three-stage requirement applies to the required patch-conflict exception.

Anything else, such as an unexpected refusal, a staged conflict outside both rules, a missing control or reference record, or a slot the manifest calls one class and its data another, fails the cohort.
Not applicable is no waiver.

## The commands

Every case runs under one policy: `GOFLAGS=-p=4`, `GOTOOLCHAIN=local`, `GOENV=off`, `GOPROXY=https://proxy.golang.org|direct`, `GOSUMDB=sum.golang.org`, the job's one `GOCACHE` and `GOMODCACHE`, and Go's default `CGO_ENABLED` with the runner's `gcc`.
An original-layout case runs in `packages/envoy`, `packages/daemon`, `packages/envoy/infra`, `tools` and `scripts/nats-census`, each with the nearest `go.work` and `GOWORK=off` in the last; a root case runs in the root.
In each module directory it runs `go env -json`, `go list -deps -test` with module versions and sums, `go mod verify` and `go list -e -find`, and then `go build -o /dev/null ./...` and `go vet ./...` for all modules.
Without `-o /dev/null`, `go build` would write the executable of a module whose `./...` is one main package into the module directory, which the brackets below watch.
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
|`run.json`|the identity: the checkout's `HEAD`, the run and attempt, the fixture ref, `F`, the manifest's SHA-256, the producer commit, the chain and each stage's tree and parents, the fetch depth, and every case commit with its tree, parents and stage|
|`manifest.json`|the manifest as fetched|
|`toolchain.json`, `setup.json`|the toolchain record and the setup commands, each batch read with the object IDs it was given on standard input|
|`cases/<slot>.json`|one case's full command records: argv, working directory, start, end, exit, complete stdout and stderr, the policy variables it ran under and its brackets|
|`results.json`, `comparisons.json`, `coverage.json`|each case's class, state and failure, each pair's judgement, and each listing's coverage|
|`timings.json`|each case's start, end and seconds, `df` and the cgroup memory figures, written after the case and before the next starts|
|`verdict.json`|whether the cohort is complete and whether it passes, with every failure|

A hard timeout, a lost runner or an out-of-memory kill uploads nothing past the last case written: missing evidence is no pass, and a partial observation is never a partial pass.
The run's own output is `output.log` beside them.
A verdict is final for its head: the proof refuses an evidence directory that already holds one.

## The test

`lib/carry-root-replay.test.ts` runs the real driver, from a copy placed under a temporary checkout, against a fixture it builds with plain git: staged commits and an index over small Go modules, with case commits of the layout above.
Its passing cohort requires the staged fixture and all case trees to be fetched from real Git objects, and one pinned head's message is multibyte UTF-8, so the batch reads must frame by bytes.
It holds a passing cohort, and a fixture that breaks each rule above, one at a time, failing by name: a wrong final parent shape, an empty, duplicate, unreadable or overlong chain, a changed stage tree, a broken first-parent link, a case on `S0`, an empty later stage, more than 25 stage parents, duplicate, extra, missing or unordered stage cases, an absent or wrong `stage_commit`, an extra, missing or changed root entry in `F`, a retained `.github` entry, a `manifest.json` that is not a `100644` blob, a case commit with the wrong parents, a tree that differs from the manifest, a wrong producer tools tree, an absent or unreachable ref, a duplicate or missing slot, an added conflict block, a refusal called not applicable, a false R2 condition, a missing provenance field, a changed diagnostic, an omitted package and a failed module acquisition read as an unchanged failure.
Its overlong chain holds distinct well-formed IDs, so only the length bound can refuse it.
It needs `git`, `go`, a C compiler and the C++ compiler `g++`, which the driver records.
