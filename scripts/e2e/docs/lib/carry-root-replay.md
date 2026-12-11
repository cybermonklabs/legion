# lib/carry-root-replay.py

The driver of [`carry-root-replay.sh`](../carry-root-replay.md): it fetches the fixture index commit, checks it, runs a fresh `go build`, `go vet` and package listing on every case tree, judges the slots, and writes the record.
Python 3.11 or later, standard library only, and the Go, Git and C toolchains of the runner.

```sh
CARRY_ROOT_REPLAY_EVIDENCE_DIR=$dir python3 scripts/e2e/lib/carry-root-replay.py   # exit 0: complete cohort, every judgement passed
```

It takes no argument and no other input: a call with an argument exits 2, and a missing evidence variable fails the run.
Everything else is fixed in [`carry-root-replay.pins.json`](../../lib/carry-root-replay.pins.json), which the driver reads from its own directory:
the pinned commits `P0`, `main` and `P′` and `P′`'s tree, the origin URL, the five folded modules, the root module path, the evidence variable's name, the ref prefix, the ten frozen heads and the producer's pins that the manifest must repeat.
A test points the driver at a local fixture by placing its own copy of the pins file beside a copy of the driver, so the driver has no switch for another fixture.
The origin must be an anonymous `https` or `file` URL.
Git runs with no credential helper, no askpass, no extra header, no hooks and no global or system configuration.

## The parts

|part|what it does|
|:---|:---|
|`fixture_identity`|computes `HEAD:tools`, derives the ref, fetches `F` with depth 1 into a scratch bare repository, checks the manifest and bounded chain, then fetches that exact `F` again with depth `len(chain)+3`; requires exactly `[P′, chain[0]]` as `F`'s parents and `P′`'s pinned tree before it reads any stage, then reads every stage and requires each stage root to be exactly `P′`'s root without `.github`, listing each distinct stage tree once; requires each run slot's case commit among its stage's extra parents before it reads the case commits; and writes `run.json` and `manifest.json`|
|`read_commits`|reads a list of commits through one `git cat-file --batch`, frames each reply as bytes by its declared size, checks each reply's ID and type, keeps every parent header, a duplicate included, and names a commit that is missing, truncated or not a commit|
|`validate_manifest`, `judge_slot`|check the manifest's identity, pins and the 83 slots, require a unique nonempty chain no longer than the run slots plus `S0`, and recompute each slot's class from its own control and reference data; each run slot must name a stage in the chain, and non-run slots publish neither a commit nor a stage|
|`validate_index_tree`, `validate_index`|check `F`'s exact root; then each stage's 25-parent cap, `S0 -> P′`, every first-parent link and every later stage's nonempty batch, no case commit twice, every case exactly once among its assigned stage's extra parents in slot-ID order, and each case's own tree and parents|
|`toolchain`|records the Go and native toolchains and the runner image|
|`Cases.execute`|loads a case tree into the detached `P′` worktree, runs the commands in each module directory, and keeps the source-state brackets|
|`compare`, `snapshot`|aggregate exits and diagnostic multisets of one pair, after the module-path and file-path rewrites|
|`coverage_snapshot`, `coverage_comparison`|package listings and the check that each root listing names every package of the folded modules|
|`run_cohort`|orders the cases, runs them, writes each case's record before the next starts, and returns the verdict|

`F`'s root is exactly `P′`'s root without `.github`, plus `manifest.json` as a `100644` blob.
Each stage root is exactly `P′`'s root without `.github` and without a manifest.
All retained root entries keep their original mode, kind and object ID.
The producer's measured layout puts all `H` and `Arm1` run slots in `S1` and one module-fold case commit in each later stage; `S0` has no case parent.
The driver does not require that grouping: it accepts any chain that passes the checks of `fixture_identity` and `validate_index`, and checks no head boundary.
Stages use the fixed fixture author, committer and date, and message `Replay fixture stage <i> for producer tools tree <12hex>`.
Their IDs do not depend on the manifest.
The chain lists them newest first, and each run slot's `stage_commit` identifies the stage whose parent list contains its case commit.
The parent cap does not establish publication timing; the producer measures batch checks separately.

The slot rules, the policy, the records and the comparisons are those of [`carry-root-replay.sh`'s document](../carry-root-replay.md).
The driver's comparison is the one the PILOT comparator `compare-builds.py` made: the same module-path prefixes, the same file-path rewrite, the same aggregate exit, the same multiset of diagnostic lines.
What it changed is where the records come from: a fresh command record with its source-state brackets, never a saved one, and a missing field fails the run.

## How it fails

Every failure is a message that names the cause, printed to standard error and kept in `verdict.json`.
A failure that stops the run is raised where it is found, so the run writes no record of a case it did not reach, and `results.json` shows which case was running.

|the run finds|it prints, and exits 1|
|:---|:---|
|the evidence variable unset, or a directory that already holds a verdict|`missing prerequisite` naming it|
|the ref absent at the first fetch|`missing prerequisite: fixture ref <ref>`, with git's exit status|
|the exact `F` absent at the second fetch, or that fetch naming another commit|`missing prerequisite: pinned fixture commit <F>`, with git's exit status, or `fixture commit changed between fetches`|
|`P′` absent after the second fetch, or with another tree|`missing prerequisite: P' <P′>`, with git's exit status, or `P' tree differs from pin`|
|`F`, a stage or a case commit missing, truncated or of another type in the batch read|`missing prerequisite: fixture commit <id>`, `missing prerequisite: fixture stage <id>` or `missing prerequisite: case commit <id>`, then `is missing`, `is truncated`, `is a <type>, not a commit`, `has an unreadable cat-file header` or `has no single tree header`|
|a wrong first parent, an extra, a missing or a reordered final parent|`wrong index parent`, or `wrong index parents: F must have exactly [P', chain[0]]`|
|an extra, a missing or a changed root entry in `F`'s tree, a kept `.github`, or a `manifest.json` that is not a `100644` blob|`fixture index tree must be P' tree without .github plus manifest.json`, followed by each difference: `extra entry <name>`, `missing entry <name>`, `changed entry <name>`, `.github kept`, or `manifest.json is <mode> <kind>, not 100644 blob`|
|an empty, duplicate, unreadable or overlong chain|`fixture chain length`, `fixture chain must contain unique stages`, or `fixture chain stage`|
|a changed stage tree, a broken first-parent link, a case on `S0`, an empty later stage or more than 25 parents|`fixture stage tree must be P' tree without .github`, `broken stage first-parent link`, `S0 must have only P' as parent`, `stage introduces no run case`, or `stage must have at most 25 parents`|
|an absent, unknown or wrong slot stage, or duplicate, missing, extra or unordered stage cases|`provenance field stage_commit`, `stage_commit is not in chain`, `commit_sha is not a direct stage parent`, `duplicate case commit in manifest`, or `missing, extra, duplicate or unordered stage case parent`|
|a producer `tools/` tree that differs from the checkout's|`producer tools-tree mismatch`|
|a missing slot, a duplicate slot or a slot of another identity|`missing slot or unexpected slot`, `duplicate slot`, `slot identity differs`|
|a case tree or parents that differ from the manifest or the arm's rule|`case tree differs from manifest`, `wrong case-commit parents`|
|an added conflict block, an unexpected refusal, an unreadable stage inventory, a missing R2 stage, or a false R2 condition|the slot's id and the path, for example `added conflict block or path`, `unexpected carry refusal (not-applicable is not a waiver)`, `staged path has an unreadable stage inventory`, `staged path lacks stages 1/2/3`, `R2 condition is false`|
|a missing provenance field in the manifest or in a command record|`missing prerequisite: provenance field <name>`|
|a missing tool, a failed toolchain or module acquisition|`missing prerequisite: tool <name>`, or the command that failed with its exit status|
|a change in `HEAD`, the case tree, the status or a selected blob between two brackets|`source-state mutation at bracket <name>`, with the diff in the case record|
|a command whose policy differs from the pinned one|`execution policy mismatch`|
|a pair that differs in an exit or a diagnostic|the case, the command kind and `changed diagnostic` or `changed aggregate exit`|
|a root listing that omits a package of a folded module|the case and the package|
|a cohort that did not account for every slot|`incomplete cohort`|

## The test

[`carry-root-replay.test.ts`](../../lib/carry-root-replay.test.ts) is a Bun test that runs this driver against local fixtures.
Its passing fixture is a small cohort, with real `go build`, `go vet` and `go list` of small modules, whose pairs agree and one of whose old failures is unchanged; the evidence directory it leaves is complete.
Each other fixture breaks one rule and the test asserts the exit status and the named failure; the failures of the manifest and the index end the run before any case compiles.
The staged faults include final-parent shape, chain bounds before the second fetch, exact stage roots, a case on `S0`, an empty later stage, the stage parent cap, first-parent links, duplicate, extra or missing stage cases, and absent or wrong slot stage assignments.
Its overlong chain holds distinct well-formed IDs, so only the length bound can refuse it, and a duplicate chain is a separate fault.
One pinned head's message is multibyte UTF-8, so the passing cohort reads a commit whose byte size differs from its character count.
It also checks that ordinary modify/delete conflicts (`[1, 2]` and `[1, 3]`) pass while an empty stage inventory or a required patch-conflict path lacking stages `1, 2, 3` fails by name.
It skips on a host that lacks a program it needs, through the host-tool gate of `@legion/test-fixtures`; the driver itself does not skip: it fails naming a missing tool.
