# lib/carry-root-replay.py

The driver of the batch wrappers [`carry-root-replay-<batch>.sh`](../carry-root-replay.md): it fetches the fixture index commit, checks the whole fixture, runs a fresh `go build`, `go vet` and package listing on every case tree of one batch, judges the slots, and writes the batch's record.
Python 3.11 or later, standard library only, and the Go, Git and C toolchains of the runner.

```sh
CARRY_ROOT_REPLAY_EVIDENCE_DIR=$dir python3 scripts/e2e/lib/carry-root-replay.py <batch>   # exit 0: complete batch, every judgement passed
```

It takes exactly one argument, a batch name, and no other input.
No argument, two, or a name it does not know prints one line on standard error naming the known batches, writes no evidence and exits 2; a missing evidence variable fails the run.
The known batches are each pinned head, `pprime`, and `<head>-s1`, `<head>-s2` and `<head>-s3` for each split head.
Everything else is fixed in [`carry-root-replay.pins.json`](../../lib/carry-root-replay.pins.json), which the driver reads from its own directory:
the pinned commits `P0`, `main` and `P′` and `P′`'s tree, the origin URL, the five folded modules, the root module path, the evidence variable's name, the ref prefix, the ten frozen heads and the producer's pins that the manifest must repeat.
[`carry-root-replay.batches.json`](../../lib/carry-root-replay.batches.json), beside it, holds `split_heads`: the heads with eight run cases, whose batch can split into three sequence sub-batches, each one a key of the pins' `heads`.
The manifest's producer pins do not repeat it.
A test points the driver at a local fixture by placing its own copies of the pins and batches files beside a copy of the driver, so the driver has no switch for another fixture.
The origin must be an anonymous `https` or `file` URL.
Git runs with no credential helper, no askpass, no extra header, no hooks and no global or system configuration.

## The parts

|part|what it does|
|:---|:---|
|`batch_table`|names each known batch with its labels in run order: a head's `H`, `Arm1`, then each sequence's `T(H)` and `Arm3`; `pprime`'s original-layout listing, then its three `T(P′)`; a split head's `H`, `Arm1` and one sequence's `T(H)` and `Arm3`; and refuses a split head that is not a pinned head, or one named twice|
|`fixture_identity`|computes `HEAD:tools`, derives the ref, fetches `F` with depth 1 into a scratch bare repository, checks the manifest and bounded chain, then fetches that exact `F` again with depth `len(chain)+3`; requires exactly `[P′, chain[0]]` as `F`'s parents and `P′`'s pinned tree before it reads any stage, then reads every stage and requires each stage root to be exactly `P′`'s root without `.github`, listing each distinct stage tree once; requires each run slot's case commit among its stage's extra parents before it reads the case commits; and writes `run.json`, which names the batch, and `manifest.json`|
|`read_commits`|reads a list of commits through one `git cat-file --batch`, frames each reply as bytes by its declared size, checks each reply's ID and type, keeps every parent header, a duplicate included, and names a commit that is missing, truncated or not a commit|
|`validate_manifest`, `judge_slot`|check the manifest's identity, pins and the 83 slots, require a unique nonempty chain no longer than the run slots plus `S0`, and recompute each slot's class from its own control and reference data; each run slot must name a stage in the chain, and non-run slots publish neither a commit nor a stage|
|`validate_index_tree`, `validate_index`|check `F`'s exact root; then each stage's 25-parent cap, `S0 -> P′`, every first-parent link and every later stage's nonempty case parents, no case commit twice, every case exactly once among its assigned stage's extra parents in slot-ID order, and each case's own tree and parents|
|`check_split_heads`|requires each split head's six root slots, `T(H)` and `Arm3` of each sequence, to be class `run`, before any case runs|
|`toolchain`|records the Go and native toolchains and the runner image|
|`Cases.execute`, `Cases.inventory`|loads a case tree into the detached `P′` worktree, runs the commands in each module directory, and keeps the source-state brackets; `inventory` runs a module's dependency inventory, verification and listing, and for an `Arm1` case runs `go mod download` after a failed inventory that the control-conflict rule covers|
|`control_conflict`, `source_failures`|the `Arm1` control-conflict rule: whether every error line of a failed command reports a position, and every position lies in a listed conflicted path that holds a conflict block and no NUL byte; and the source failures of an `Arm1` case, one for each command and conflicted path|
|`compare`, `snapshot`|aggregate exits and diagnostic multisets of one pair, after the module-path and file-path rewrites; a pair against an `Arm1` that carries a source failure has the state `source_failure` and fails by name|
|`coverage_snapshot`, `coverage_comparison`|package listings and the check that each root listing names every package of the folded modules; an `Arm1` entry with a source failure has the state `source_failure`, and a coverage check against it fails by name|
|`memory_figures`, `resources`|the checkpoint after each case: `df -k` of the scratch, and `memory.current` and `memory.peak` of the driver's own cgroup|
|`run_batch`|verifies the whole fixture, runs the batch's cases in order, writes each case's record and checkpoint before the next starts, and returns the batch's verdict|

`F`'s root is exactly `P′`'s root without `.github`, plus `manifest.json` as a `100644` blob.
Each stage root is exactly `P′`'s root without `.github` and without a manifest.
All retained root entries keep their original mode, kind and object ID.
The producer's measured layout puts all `H` and `Arm1` run slots in `S1` and one module-fold case commit in each later stage; `S0` has no case parent.
The driver does not require that grouping: it accepts any chain that passes the checks of `fixture_identity` and `validate_index`, and checks no head boundary.
Stages use the fixed fixture author, committer and date, and message `Replay fixture stage <i> for producer tools tree <12hex>`.
Their IDs do not depend on the manifest.
The chain lists them newest first, and each run slot's `stage_commit` identifies the stage whose parent list contains its case commit.
The parent cap does not establish publication timing; the producer measures each stage's publication checks separately.

The slot rules, the policy, the records and the comparisons are those of [`carry-root-replay-<batch>.sh`'s document](../carry-root-replay.md).
The driver's comparison is the one the PILOT comparator `compare-builds.py` made: the same file-path rewrite, the same aggregate exit, the same multiset of diagnostic lines.
What it changed is where the records come from: a fresh command record with its source-state brackets, never a saved one, and a missing field fails the run.

The module-path rewrites are the driver's own (`PREFIXES`): each of the four `github.com/sjawhar/…` module paths, and `census`, the module path `scripts/nats-census` declares, becomes its root path.
A listed package is rewritten where it is one of those module paths or lies under one.
In a diagnostic a module path is rewritten only where it starts a token, never after a letter, a digit, `_`, `.`, `-` or `/`, so `census` leaves `scripts/nats-census` as it is.
It is rewritten only where the token ends there or goes on with `/`, whitespace, `]`, `"`, `:` or `.test]`, vet's name of a package's test variant, so `[census.test]` becomes `[github.com/cybermonklabs/legion/scripts/nats-census.test]` and the file name `census.go` stays as it is.

## An `Arm1` control's conflicts

An `Arm1` case's control is a `git merge-tree` result, which may hold conflict markers, so for that case alone the rule of [the proof's document](../carry-root-replay.md) may record a failed command as a source failure rather than a missing prerequisite.
`control_conflict` takes the output of a failed command, or the package errors of a listing, and finds each position `<path>:<line>:<column>:` or `<path>:<line>:` where a token starts.
It reads a relative path against the module directory Go ran in, and an absolute one against the worktree.
It covers the failure only when every error line, a nonblank line other than an indented continuation, a `# <package>` header or `go: downloading`, reports a position, every position lies in one of the slot's `control_conflicts.conflicted_paths`, and each such path is a regular file of the worktree with no NUL byte and a line that starts `<<<<<<<`.
`Cases.inventory` raises the inventory's missing prerequisite at once for a failure it does not cover; for one it covers it runs `go mod download`, and the module's `go mod verify` follows, each required to exit 0 as a module acquisition.
`source_failures` then lists the case's covered failures: the inventory and the listing's package errors only in a module where `go mod download` ran and both commands passed, and a failed build or vet wherever `control_conflict` covers it.
Each entry names the module, the command (`dependencies`, `listing`, `build` or `vet`), the conflicted path and the repository positions in it.
A listing's package errors that are no entry stay gaps of its coverage, so the run fails naming them, and a build or vet failure that is no entry stays compared data.

## One batch's record

The evidence directory holds one batch.
`run.json` names the batch, and `verdict.json` names the batch and its slots in run order (`batch`, `batch_slots`), with `slots` and `accounted_slots` counted over the batch.
A batch is complete when each of its slots is measured or accounted for by its class exactly once, and the exit status is 0 only for a complete, passing batch.
`run.json` still names every case commit of the whole fixture, which every batch verifies.

## The memory figures

`memory_figures` reads the `0::<path>` line of `/proc/self/cgroup`, the driver's own cgroup v2, and the integers `memory.current` and `memory.peak` in `/sys/fs/cgroup<path>`.
Its record names the cgroup and, for each figure, its path and either `bytes` or `unreadable`, the error.
A figure it cannot read, through a missing file, text that is no integer, or no single `0::` line, is recorded as unreadable, and the run goes on.
When neither figure can be read, it raises a failure naming `memory.current` and `memory.peak`, each with its path and error.
The two paths are parameters with those defaults, so a test reads files of its own; the driver itself takes no input for them.
A failed checkpoint after a case that failed is written after that case's own failure, never in its place.

## How it fails

Every failure is a message that names the cause, printed to standard error and kept in `verdict.json`.
A failure that stops the run is raised where it is found, so the run writes no record of a case it did not reach, and `results.json` shows which case was running.
A batch argument it does not take exits 2, as above, before it writes anything.

|the run finds|it prints, and exits 1|
|:---|:---|
|the evidence variable unset, or a directory that already holds a verdict|`missing prerequisite` naming it|
|a batches file whose `split_heads` names a head the pins do not, or one twice|`missing prerequisite: split_heads must name pinned heads, each once`|
|the ref absent at the first fetch|`missing prerequisite: fixture ref <ref>`, with git's exit status|
|the exact `F` absent at the second fetch, or that fetch naming another commit|`missing prerequisite: pinned fixture commit <F>`, with git's exit status, or `fixture commit changed between fetches`|
|`P′` absent after the second fetch, or with another tree|`missing prerequisite: P' <P′>`, with git's exit status, or `P' tree differs from pin`|
|`F`, a stage or a case commit missing, truncated or of another type in the `cat-file --batch` read|`missing prerequisite: fixture commit <id>`, `missing prerequisite: fixture stage <id>` or `missing prerequisite: case commit <id>`, then `is missing`, `is truncated`, `is a <type>, not a commit`, `has an unreadable cat-file header` or `has no single tree header`|
|a wrong first parent, an extra, a missing or a reordered final parent|`wrong index parent`, or `wrong index parents: F must have exactly [P', chain[0]]`|
|an extra, a missing or a changed root entry in `F`'s tree, a kept `.github`, or a `manifest.json` that is not a `100644` blob|`fixture index tree must be P' tree without .github plus manifest.json`, followed by each difference: `extra entry <name>`, `missing entry <name>`, `changed entry <name>`, `.github kept`, or `manifest.json is <mode> <kind>, not 100644 blob`|
|an empty, duplicate, unreadable or overlong chain|`fixture chain length`, `fixture chain must contain unique stages`, or `fixture chain stage`|
|a changed stage tree, a broken first-parent link, a case on `S0`, an empty later stage or more than 25 parents|`fixture stage tree must be P' tree without .github`, `broken stage first-parent link`, `S0 must have only P' as parent`, `stage introduces no run case`, or `stage must have at most 25 parents`|
|an absent, unknown or wrong slot stage, or duplicate, missing, extra or unordered stage cases|`provenance field stage_commit`, `stage_commit is not in chain`, `commit_sha is not a direct stage parent`, `duplicate case commit in manifest`, or `missing, extra, duplicate or unordered stage case parent`|
|a producer `tools/` tree that differs from the checkout's|`producer tools-tree mismatch`|
|a missing slot, a duplicate slot or a slot of another identity|`missing slot or unexpected slot`, `duplicate slot`, `slot identity differs`|
|a case tree or parents that differ from the manifest or the arm's rule|`case tree differs from manifest`, `wrong case-commit parents`|
|an added conflict block, an unexpected refusal, an unreadable stage inventory, a missing R2 stage, or a false R2 condition|the slot's id and the path, for example `added conflict block or path`, `unexpected carry refusal (not-applicable is not a waiver)`, `staged path has an unreadable stage inventory`, `staged path lacks stages 1/2/3`, `R2 condition is false`|
|a split head's root slot whose class is not `run`|`split head <head>: <slot> is <class>, not run`|
|a missing provenance field in the manifest or in a command record|`missing prerequisite: provenance field <name>`|
|a missing tool, a failed toolchain or module acquisition|`missing prerequisite: tool <name>`, or the command that failed with its exit status, such as `missing prerequisite: module acquisition/download: <module> (exit 1)`|
|a change in `HEAD`, the case tree, the status or a selected blob between two brackets|`source-state mutation at bracket <name>`, with the diff in the case record|
|a command whose policy differs from the pinned one|`execution policy mismatch`|
|a pair that differs in an exit or a diagnostic|the case, the command kind and `changed diagnostic` or `changed aggregate exit`|
|a run `Arm3` compared or covered against an `Arm1` that carries a source failure|`<case>: compared against <Arm1>, which carries a recorded source failure`, or `covered against` for its coverage check|
|a root listing that omits a package of a folded module|the case and the package|
|neither memory figure readable after a case|`missing prerequisite: memory figures`, then `memory.current` and `memory.peak`, each `unreadable at <path>: <error>`|
|a batch that did not account for every slot of the batch|`incomplete batch <batch>`|

A source failure that the `Arm1` control-conflict rule records is no failure of the run: the case stays `measured`, and the batch passes unless a pair fails.

## The test

[`carry-root-replay.test.ts`](../../lib/carry-root-replay.test.ts) is a Bun test that runs this driver against local fixtures.
It runs each of the fixture's eleven batches, and one sub-batch, as a row of its own: each compiles in a Go cache of its own, as each job does.
Each is complete and passing with exactly its slots in run order, and the eleven batches together account for every one of the 83 slots and `P′`'s listing exactly once.
Its batches run small modules with real `go build`, `go vet` and `go list`, whose pairs agree and one of whose old failures is unchanged; the evidence directory a batch leaves is complete.
Head 3's `Arm1` control holds conflict markers in a Go test file's import block, and its carries stage that path as ordinary pre-move conflicts: its batch passes, and its `Arm1` is measured with a source failure of its inventory, listing, build and vet, `go mod download` among its commands, and a `source_failure` coverage entry.
Each other fixture breaks one rule, runs in a batch that holds the fault, and the test asserts the exit status, the named failure and the batch's incomplete verdict; the failures of the manifest and the index end the run before any case compiles.
A broken slot of one head fails another head's batch too, and a split head whose root slot is not `run` fails its sub-batch.
Run through the driver's own `main` with a `memory_figures` that reads neither figure, a batch fails after its first case, whose record stays, and a batch whose case failed names that case's failure first and the memory failure after it.
The staged faults include final-parent shape, chain bounds before the second fetch, exact stage roots, a case on `S0`, an empty later stage, the stage parent cap, first-parent links, duplicate, extra or missing stage cases, and absent or wrong slot stage assignments.
Its overlong chain holds distinct well-formed IDs, so only the length bound can refuse it, and a duplicate chain is a separate fault.
One pinned head's message is multibyte UTF-8, so a `cat-file --batch` read frames a commit whose byte size differs from its character count.
It also checks that ordinary modify/delete conflicts (`[1, 2]` and `[1, 3]`) pass while an empty stage inventory or a required patch-conflict path lacking stages `1, 2, 3` fails by name.
It skips on a host that lacks a program it needs, or a cgroup v2 directory with a memory figure the driver can read, through the host-tool gate of `@legion/test-fixtures`; the driver itself does not skip: it fails naming a missing tool.
Four rows need python3 alone and never skip.
One runs the repository's own driver with no batch, two, an unknown one and a sub-batch of a head it does not split, and requires exit 2, one line naming exactly the batches its wrappers pass, and no evidence.
Another calls `memory_figures` on files of its own: both readable, one missing or no integer, neither readable, and no `0::` line.
The third builds an original-layout listing record of the package `census` and a root one of `github.com/cybermonklabs/legion/scripts/nats-census`, and requires `coverage_snapshot` to map the first to the second, `coverage_comparison` to be `met`, and `normalized` to rewrite `# census`, `# [census]`, `[census.test]` and `[github.com/sjawhar/envoy.test]` and to leave each `nats-census` path and `census.go` as it is.
The fourth builds `Arm1` case records whose module fails at a test file with a conflict block in its import block, and requires `source_failures` to record the inventory, listing, build and vet failures there, `coverage_snapshot` to give the entry the state `source_failure`, and `compare` and `coverage_comparison` of a run `Arm3` against it to fail by name;
in a record whose listing error has no position, whose build failure has no position and whose vet failure has a position outside the listed path, only the inventory is recorded, and the listing error stays a gap of the coverage.
One more row needs python3 and go, and skips without go outside CI.
It runs `Cases.inventory` with the real go, no proxy and no workspace on tiny modules of its own with no dependency, through a stand-in go that fails `go mod download` or `go mod verify` on demand.
It requires a conflict-marker error in a listed path to run `go mod download` and `go mod verify` and to be recorded as a source failure of the inventory and the listing, and each of these to stay a named missing prerequisite: an error outside the listed paths, an error in a listed path that holds no `<<<<<<<` line or a NUL byte, an import cycle that Go reports with no position though `go mod download` and `go mod verify` pass, and a failing `go mod download` or `go mod verify`.
