# carry-root-replay-&lt;batch&gt;.sh

- `carry-root-replay-<batch>.sh`, one wrapper for each fixed batch of the replay cohort

  run by hand as GitHub-hosted proofs on a pushed branch, they build, vet and list the Go packages of ten frozen pull-request heads before and after the carry folds the five Go modules into the root module, and of the fold's three moves applied to the pinned base alone,
  one batch to a job, and each fails unless every before-and-after pair of its batch agrees as the rules below say, with a complete record of each command and its inputs

```sh
for batch in 6106 7470 7722 7733 7782 7807 7810 7812 7816 7820 pprime; do gh workflow run e2e.yaml --repo cybermonklabs/legion --ref legion/INFRA-8350 -f script=carry-root-replay-$batch; done
CARRY_ROOT_REPLAY_EVIDENCE_DIR=<empty directory> bash scripts/e2e/carry-root-replay-6106.sh   # one batch, on a checkout of the branch
```

This is the Go half of the replay proof that each operation of `legion-carry` (`tools/moves/README.md`) passes before a move uses it.
The carry makes the moved trees: `module_merge` folds five Go modules into one, a patch changes `MODULE.bazel` and `BUILD.bazel`, and `bazel_format` formats the result with the checkout's native Gazelle.
This proof does not make them and does not run Bazel.
It takes the trees as public Git commits, compiles and vets each one fresh on the runner, and compares each result with the same command on the tree before the move.

## The batches

The cohort's cases do not fit one job's 32 minutes, so they run as fixed batches, each in a job of its own.
A batch holds whole heads, so both sides of each comparison run in the same job.
Each wrapper execs [`lib/carry-root-replay.py`](lib/carry-root-replay.md) with its batch name written in the wrapper, and takes no argument of its own.

|batch|its slots, in run order|run cases in the published manifest|
|:---|:---|:---|
|`6106`, `7733`, `7810`, `7812`, `7816`, `7820`|`<pr>/H`, `<pr>/Arm1`, then `<pr>/s<s>/T(H)` and `<pr>/s<s>/Arm3` for s = 1, 2, 3|all 8|
|`7470`|the same|4: s2's and s3's `T(H)` and `Arm3` are required patch conflicts|
|`7722`, `7782`, `7807`|the same|5: the three `Arm3` are ordinary pre-move conflicts|
|`pprime`|`pprime/original`, `P′`'s original-layout listing and no build, then `pprime/s1`, `pprime/s2`, `pprime/s3`|3, and the listing|
|`<pr>-s<s>`, for the six heads of the first row and s = 1, 2, 3|`<pr>/H`, `<pr>/Arm1`, `<pr>/s<s>/T(H)`, `<pr>/s<s>/Arm3`|4|

A slot whose class is `run` runs its commands; any other slot is accounted for by its class.
Every batch fetches and verifies the whole fixture and judges the class of all 83 slots, so a broken fixture fails every batch.
A batch is complete only when every slot of its batch is measured or classed exactly once.

The eleven batches of the first four rows are a cohort's batches.
The 18 sequence sub-batches of the last row are dispatched only after their head's batch overran, as below.
[`lib/carry-root-replay.batches.json`](../lib/carry-root-replay.batches.json) names the six heads that have sub-batches, and the driver knows no other sub-batch.

## Dispatching a cohort

A cohort is the complete set of batches at one commit of the branch.
Dispatch all eleven together, with the one shell command above, so the batches run in parallel at the same commit, and record their eleven run IDs.
No single batch passes the cohort.
The judge, [`lib/carry-root-replay-judge.py`](lib/carry-root-replay-judge.md), reads the downloaded evidence directories of a cohort's batches, one directory for each batch, and accepts or refuses the cohort against the values of the record made before the dispatch: the commit `Y`, `F`, the manifest's SHA-256 and the producer commit `X`.

```sh
python3 scripts/e2e/lib/carry-root-replay-judge.py --y <Y> --fixture <F> --manifest-sha256 <hex> --producer <X> <evidence dir>...   # exit 0: the cohort is accepted
```

A batch of another dispatch, or of another commit, never joins a cohort.

## When a batch overruns

A batch whose job reaches the 32 minutes of its row is no pass for that batch.
For a head with eight run cases, run that head's three sub-batches in its place, at the same commit:

```sh
for batch in 6106-s1 6106-s2 6106-s3; do gh workflow run e2e.yaml --repo cybermonklabs/legion --ref legion/INFRA-8350 -f script=carry-root-replay-$batch; done
```

Each sub-batch runs the head's `H` and `Arm1` again beside one sequence's `T(H)` and `Arm3`, so both comparisons still run in one job.
The sub-batch wrappers ship in the same commit as the head batches, so a split keeps the cohort's commit.
The batches `7470`, `7722`, `7782`, `7807` and `pprime` have no sub-batches: an overrun of one of them stops the cohort, it is reported with its measurements, and nothing more of that cohort is dispatched.
Splitting one of them needs a new commit, so a new cohort.
No limit is raised, no larger runner is used and no case is dropped.

## When it runs

Each wrapper's row of `.github/e2e-scripts.json` is `dispatch_only`, so only a dispatch of the branch runs it, never the `e2e` label or the nightly.
The proof reads the commit `HEAD:tools` of its checkout: the fixture it fetches is named by the first 12 hex characters of that tree, and the tools tree is the carry's own source.
A run on a commit whose `tools/` tree has no published fixture fails at once, naming the ref.
Each job takes its row's 32 minutes, `ubuntu-24.04`, no worker image and no apt package.
It keeps no cache between runs: `actions/setup-go` runs with `cache: false`, and the job's Go build and module caches, under the runner's temporary directory, live for this run alone.
A batch therefore compiles its Go standard library and dependencies afresh, in its own job.
A run of one batch costs at most $0.242 at the gross list prices of the two jobs it starts (`select` on arm64 for 10 minutes, `proof` on x64 for 32 minutes), a cohort of eleven batches $2.66, and $0 billed while the repository is public.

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
Each later stage has the previous stage as first parent, then one or more case parents sorted by slot ID, with at most 25 parents in total.
The producer's measured layout puts all `H` and `Arm1` run slots in `S1` and one module-fold case commit (`T_s(H)`, `Arm3_s`, or `T_s(P′)`) in each later stage in slot-ID order, making 52 stages including `S0` for the ten-head cohort.
The driver does not require that grouping: it accepts any chain that meets the structural rules here, and checks no head boundary.
`F` has exactly two parents, `[P′, Sk]`, so its first parent remains the pinned base and its publication fast-forwards `Sk`.
A parent cap alone does not prove that a stage's publication checks fit their time limit; each stage needs measured timing.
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
Every run case occurs exactly once across the stages' case parents and assignments, with no extra case parent.
Each non-run slot holds the carry's refusal or its staged conflict, the pre-move control's conflicts, the native `git apply --3way` reference and the four R2 conditions, so the driver can judge the slot from the manifest alone.
The manifest also names the producer commit, the producer's `tools/` tree, the harness hash and the pins the driver holds.
It holds no Job name, bucket, host or build-machine path.

The program that makes the commits runs in a build Job at the producer commit and is not part of this repository.
What is fixed here is the format above, which the driver checks, so a fixture that does not match it fails the run before any command compiles.

## What a run does

1. It takes the batch name its wrapper passes.
   No name, two, or a name it does not know exits 2, naming the known batches, and writes no evidence.

2. It computes `HEAD:tools`, derives the ref, and fetches `F` anonymously from the pinned origin with `--depth=1`.
   It reads the manifest, checks the producer's tools tree against `HEAD:tools`, and requires a nonempty list of unique stage IDs.
   The list cannot have more entries than the run slots plus `S0`, because every later stage must introduce at least one case.
   It then fetches that same exact `F` commit, not the moving ref, with `--depth=len(chain)+3`.
   This holds the complete chain, `P′`, and every case commit and tree.

3. It checks the whole fixture, whichever batch it runs: `F` has exactly `[P′, chain[0]]` as parents and `P′` has the pinned tree.
   `F`'s root entries are `P′`'s root entries less `.github`, each with `P′`'s mode, kind and object ID, plus `manifest.json` as a `100644` blob, and nothing else.
   Only then does it read the stages, all of them through one `git cat-file --batch`, and every stage has exactly the same root without the manifest; a tree ID names one tree, so each distinct stage tree is listed once.
   Every run slot's `stage_commit` belongs to the chain and directly parents its `commit_sha`, which it checks from the stages alone before it reads the case commits through one more `git cat-file --batch`.
   Each `cat-file --batch` read frames every object by its declared size in bytes and keeps every parent header, a duplicate included.
   Every stage has at most 25 parents.
   `S0` has only `P′` as parent; each later stage links to its predecessor as first parent and introduces at least one case parent.
   The manifest has exactly the 83 slots, each once, and no case commit twice.
   Each stage's remaining parents equal exactly its assigned cases in slot-ID order, with no missing, duplicate or extra case or assignment.
   Each case commit's tree equals the slot's `tree`, and its own parents follow the table above.

4. It recomputes each slot's class from the slot's own data, and fails when the manifest's `class` differs.
   It fails, too, when a head the batches file splits has a root slot whose class is not `run`.

5. It records the toolchain once: the SHA-256 of `go` and of `compile`, `link`, `vet`, `asm` and `cgo`, the resolved `gcc`, `g++` and `ld` with their versions and hashes, the packages `gcc g++ binutils libc6-dev`, and the runner image's name and version.

6. It makes one detached worktree at `P′`, and for each case of its batch, in the batch's order, loads the case's tree into the index and the worktree with `git read-tree --reset -u`, without moving `HEAD`, and runs the commands below.

7. It judges the pairs and the coverage, and writes the verdict.
   Its exit status is 0 only when the batch is complete and every judgement passes.

## The slot classes

A slot ends in exactly one class:

|class|which slots|what the driver requires|
|:---|:---|:---|
|run|`H`, `Arm1` and `T_s(P′)` always; `T_s(H)` and `Arm3_s` when the carry exited 0|its commands run|
|ordinary pre-move conflict|an `Arm3_s` whose carry exited 2|every staged path is a path the head's `Arm1` control conflicts at, with no more conflict blocks there|
|required patch conflict|a `T_s(H)` the patch refused, or an `Arm3_s` path that carries a patch conflict|all four conditions hold against the native `git apply --3way` reference: the head's edit overlaps a patch hunk; the conflict equals the reference's, block for block; the carry exited 2 with stages 1, 2 and 3 and markers with the branch on one side and the patch on the other; and every other path is as clean as in `Arm1`|

An ordinary modify/delete conflict may lack stage 2 or 3; the three-stage requirement applies to the required patch-conflict exception.

Anything else, such as an unexpected refusal, a staged conflict outside both rules, a missing control or reference record, or a slot the manifest calls one class and its data another, fails every batch.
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

### An `Arm1` control's conflicts

An `Arm1` control is the `git merge-tree` result of its head on `P′`, so where the control conflicts, its tree holds conflict markers.
For an `Arm1` case alone, a failed command of a module is recorded as that case's source failure, not as a missing prerequisite, only when all of these hold:
every error line it prints reports a position, `<path>:<line>:<column>:` or `<path>:<line>:`, in its output or, for the listing, in a package's error;
every position, read against the module directory, lies in a path that the manifest lists in the slot's `control_conflicts.conflicted_paths`;
that path is a regular file of the case tree that holds no NUL byte and a line that starts `<<<<<<<`;
and, for the dependency inventory and the listing, `go mod download` and then `go mod verify` both exit 0 in that module.
A failed inventory that its positions cover does not stop the case: `go mod download` runs in that module right after it, with the module's own environment and `go.work` selection, and the module's `go mod verify`, listing, build and vet follow as in every case.
A download or verification that fails is a failed module acquisition, which fails the run by name.
A listing's package errors count only in a module where that proof ran.
Every other failed inventory or listing, such as one that reports no position, stays a named missing prerequisite.
A build or vet failure whose every position lies in such a path is a source failure too;
one with no position, or with a position anywhere else, stays compared data, as an old failure of any case does.
`results.json` keeps the case `measured` and lists its `source_failures`, each with the module, the command, the conflicted path and the positions in it, and `coverage.json` records the case's entry as `source_failure`, naming each one.
A recorded source failure alone fails neither the batch nor the cohort.
An `Arm1` that carries one satisfies no comparison and no coverage check: each run `Arm3_s` compared or covered against it fails by name.

## The comparisons

Two comparisons, never merged: each run `T_s(H)` against its `H`, and each run `Arm3_s` against its `Arm1`.
Both sides of each comparison are in the same batch.
For each of `go build` and `go vet`, the aggregate exit and the full multiset of errors and warnings must match after the map's module-path and file-path rewrites.
`go: downloading` lines and blank lines are not diagnostics.
A command that failed before and fails the same way after is labelled `unchanged old failure` and is not a clean tree; a command that passed before still passes; a new failure, a failure that disappears and a changed diagnostic each fail the case.
The three `T_s(P′)` cases have no pair: each must build and vet clean.

Coverage is its own check.
Each root listing must name every package of the five folded modules of the tree it came from, after the same rewrites; `P′`'s own original-layout listing is the baseline of the `T_s(P′)` cases and is not a build case.
A package that the root listing omits, a failed listing and a package error each fail by name, except an `Arm1` listing's package errors that the rule above records.

## Evidence

`CARRY_ROOT_REPLAY_EVIDENCE_DIR` holds one batch's record, which the job uploads whether the run passes or fails:

|file|holds|
|:---|:---|
|`run.json`|the identity: the batch, the checkout's `HEAD`, the run and attempt, the fixture ref, `F`, the manifest's SHA-256, the producer commit, the chain and each stage's tree and parents, the fetch depth, and every case commit of the whole fixture with its tree, parents and stage|
|`manifest.json`|the manifest as fetched|
|`toolchain.json`, `setup.json`|the toolchain record and the setup commands, each `cat-file --batch` read with the object IDs it was given on standard input|
|`cases/<slot>.json`|one case's full command records: argv, working directory, start, end, exit, complete stdout and stderr, the policy variables it ran under and its brackets|
|`results.json`, `comparisons.json`, `coverage.json`|each case's class, state and failure, an `Arm1` case's source failures, each pair's judgement, and each listing's coverage|
|`timings.json`|each case's start, end and seconds, `df -k` of the job's scratch and the memory figures of the driver's own cgroup, written after the case and before the next starts|
|`verdict.json`|the batch and its slots in run order, whether the batch is complete and whether it passes, with every failure|

The memory figures come from the driver's own cgroup: the `0::<path>` line of `/proc/self/cgroup` names it, and the driver reads `memory.current` and `memory.peak` in `/sys/fs/cgroup<path>`.
A figure it cannot read is recorded as unreadable, with its path and error.
When it can read neither, the run fails naming both, after the case's own failure where the case failed too.
A hard timeout, a lost runner or an out-of-memory kill uploads nothing past the last case written: missing evidence is no pass, and a partial observation is never a partial pass.
The run's own output is `output.log` beside them.
A verdict is final for its head: the proof refuses an evidence directory that already holds one.

## The test

`lib/carry-root-replay.test.ts` runs the real driver, from a copy placed under a temporary checkout, against a fixture it builds with plain git: staged commits and an index over small Go modules, with case commits of the layout above.
It runs each of the fixture's eleven batches, each complete and passing with exactly its slots in order, and one sub-batch, and checks that the eleven batches account for every slot and `P′`'s listing exactly once.
Head 3's `Arm1` control holds conflict markers in a Go test file's import block, and its three carries stage that path as ordinary pre-move conflicts, so its batch passes with that `Arm1` measured and recorded as a source failure of its inventory, listing, build and vet, after `go mod download` and `go mod verify` pass.
Its batches require the staged fixture and all case trees to be fetched from real Git objects, and one pinned head's message is multibyte UTF-8, so the `git cat-file --batch` reads must frame by bytes.
It holds a fixture that breaks each rule above, one at a time, run in a batch that holds the fault, failing by name: a wrong final parent shape, an empty, duplicate, unreadable or overlong chain, a changed stage tree, a broken first-parent link, a case on `S0`, an empty later stage, more than 25 stage parents, duplicate, extra, missing or unordered stage cases, an absent or wrong `stage_commit`, an extra, missing or changed root entry in `F`, a retained `.github` entry, a `manifest.json` that is not a `100644` blob, a case commit with the wrong parents, a tree that differs from the manifest, a wrong producer tools tree, an absent or unreachable ref, a duplicate or missing slot, an added conflict block, a refusal called not applicable, a false R2 condition, a split head whose root slot does not run, a missing provenance field, a changed diagnostic, an omitted package and a failed module acquisition read as an unchanged failure.
An added conflict block of head 1 fails batch `pprime` too.
With a memory reader that reads neither figure, a batch fails after its first case, whose record stays, and a batch whose case failed names that case's failure first and the memory failure after it.
Its overlong chain holds distinct well-formed IDs, so only the length bound can refuse it.
It needs `git`, `go`, a C compiler and the C++ compiler `g++`, which the driver records, and a cgroup v2 directory whose memory figures the driver can read.
Four more rows need python3 alone: the repository's own driver refuses no batch, two, an unknown one and a sub-batch of a head it does not split, naming exactly the batches its wrappers pass;
its memory reader, given files of the row's own, records both figures, records one it cannot read, and fails naming both when it reads neither;
its rewrites, given a listing record of each layout and diagnostic text of the row's own, map `census`, the module path `scripts/nats-census` declares, to its root path, vet's test variants `[census.test]` and `[github.com/sjawhar/envoy.test]` to theirs, and leave each `nats-census` path and the file name `census.go` as they are;
and, given `Arm1` case records of the row's own, the `Arm1` rule records a conflict-marker error in a listed conflicted path as a source failure, keeps a listing error with no position a missing prerequisite though `go mod download` and `go mod verify` passed, keeps a build failure with no position and a vet failure with a position outside the listed paths as compared data, and fails a run `Arm3` compared or covered against an `Arm1` that carries a source failure.
One more row needs python3 and go: on tiny modules of its own with no dependency, the driver's module inventory records a conflict-marker error in a listed conflicted path as a source failure once `go mod download` and `go mod verify` pass;
and it keeps as a named missing prerequisite an error outside the listed paths, an error in a listed path that holds no conflict block or a NUL byte, an inventory error with no position though `go mod download` and `go mod verify` pass, and a failing `go mod download` or `go mod verify`, which a stand-in for go plants.
