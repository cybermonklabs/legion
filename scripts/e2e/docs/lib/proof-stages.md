# lib/proof-stages.sh

The stages of the builds-Job proofs that [`lib/hnsw-freeze.sh`](hnsw-freeze.md) and [`lib/index-upkeep.sh`](index-upkeep.md) run: each step's lines, logs and closed end record, the store of closed evidence, the binaries' builds, and the `EXIT` cleanup that prints the run's verdict.
Both source it; nothing runs it.
Argument parsing, case selection, the wrong builds' controls and their predicates, and the workloads stay in each of those scripts.

The caller sets `root`, the checkout, before it sources the file.
Before it calls a function, it sets `mode`, the proof's mode, which names its store prefix and its verdict (`cf-<mode>`); `output`, its absolute evidence directory, with `bin/`, `builds/` and `stages/` made; and `work`, its private `mktemp` directory, with `go-mod/` made.
It installs `trap 'cleanup "$?"' EXIT` and calls `run_end` only after its final verdict checkpoint.

## Stages

`run_stage <label> <log> <command...>` runs one step.
Its labelled begin line, its output and its end line reach both standard output, which the builds Job log keeps, and the step's log.
The end line gives the elapsed seconds, the step's exit, the exit of the copy of its output and its status, and is also written alone to `stages/<label>.txt`, the stage's closed end record, and checkpointed.
No argument or environment is printed.
The output copy stays alive during an INT or TERM sent to the process group so the driver's shutdown output can drain; the proof processes still receive the signal.

A failing command keeps its exit status even when capture or checkpointing also fails.
If the command succeeds, a capture, closed-stage write or checkpoint failure still fails the stage.
`stage_exit` and `stage_evidence` hold the two apart, so a caller that expects a step to fail, a wrong build's control, can accept that exit without accepting lost evidence.

`build <label> <tree> <target> [go build arguments...]` builds `<target>` of `<tree>/packages/envoy` into `bin/<label>` as a stage, with `-p 2`; the callers build one binary at a time.
Only after the build and the copy of its output succeed does it append the binary's SHA-256 to `binary-sha256.txt` and checkpoint that file.

## Evidence

`checkpoint <file> <name>` stores a closed small evidence file as `cf-<mode>/<name>` through the builds runner's optional `RT_STORE`, with a visible `"$RT_STORE" put <file> <name>` call that gets only `PATH` and `TMPDIR`, never `DATABASE_URL`; rt-store prints the name and the file's SHA-256.
Without `RT_STORE` it stores nothing, and it never discovers or installs a storage tool.
Evidence under `--output` is retained on success and failure.

## Cleanup and verdict

`cleanup` is the `EXIT` trap.
It explicitly binds `GOMODCACHE` to `work`'s `go-mod` child and runs `go clean -modcache` before removing the exact `mktemp` directory, each as a stage.
Go removes its read-only module-cache directories; cleanup never clears an inherited or shared cache, even when setup failed before the caller exported the private cache settings.

The helper sources [`lib/run-verdict.sh`](run-verdict.md), and `cleanup` prints the verdict through it.
A zero exit status before the caller's `run_end` is a failure.
It prints `PASS cf-<mode>; evidence: <dir>` once only if proof work, the final checkpoint and both cleanup operations succeed without a signal.
INT and TERM outside EXIT cleanup retain their signal termination status.
During EXIT cleanup, handlers record INT as 130 and TERM as 143 while still attempting both cleanup operations.
An original proof failure keeps its status ahead of cleanup signals, cleanup command failures and evidence errors.
Without a proof failure, cleanup signals take precedence over cleanup command failures, which take precedence over capture/checkpoint failures.
The failure verdict is `FAIL cf-<mode>; evidence: <dir>` on stderr.
