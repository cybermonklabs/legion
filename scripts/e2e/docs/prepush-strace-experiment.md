# prepush-strace-experiment.sh

Stage 1 of the prepush strace control: feasibility only, and it counts nothing.

```sh
bash scripts/e2e/prepush-strace-experiment.sh     # → "prepush strace experiment: PASS in <n>s: the arms are distinguished: ... (evidence: <dir>)", exit 0
gh workflow run e2e.yaml --ref <branch> -f script=prepush-strace-experiment     # the same, on a GitHub-hosted runner, at the branch's head
```

The leak guard's push tests record every program a push starts with a pinned strace 6.8 that carries upstream's `next_event` correction, which `.github/actions/install-strace/install.sh` builds and `LEGION_PREPUSH_STRACE` names.
This proof asks whether a native control can tell that recorder from the same build without the correction, on the real consumer, before any counted run.
It needs native `ptrace` and seccomp user notification, which a Legion issue pod's gVisor kernel lacks, so it runs on a GitHub-hosted `ubuntu-24.04` runner.
`.github/e2e-scripts.json` lists it as a hosted proof with `dispatch_only: true`: it proves the recorder's recipe, so the author of a change to `.github/actions/install-strace/` starts it at that change's branch, and no other change needs its two strace builds and its push runs.
Its 45-minute limit is a first-run ceiling, not a measurement.

The two arms differ in the inner recorder alone.
The corrected recorder is the checkout's `install.sh` build.
The base recorder is the build of the base recipe (`BASE_DIR`) that `ps_setup` derives from the checkout's: the same `install.sh`, and `source.json` with its `patches` list emptied, a constructed arm and not an untouched `main`.
Both arms run the same head tree, helper, overlay, launcher, supervisor, outer tracer and `LEGION_PREPUSH_STRACE` interface; [the helpers' document](./prepush-strace-helpers.md) gives the process tree, the filter, the selected query and its witness.

|step|what it runs|
|:---|:---|
|`prerequisites`|the tools, on native Linux, and a fresh evidence directory|
|`base`|the base recipe derived from the checkout's with `source.json`'s `patches` emptied, in `BASE_DIR`, and its difference, the `source.json` lines and each patch, in `base-to-head.diff`|
|`recorders`|both `install.sh` builds, their two lines of standard output, `install-identity.json` files and SHA-256s; for each, a second run that reuses the build unchanged, `install.sh --check` accepting it, and `--check` refusing a copy whose binary gained one byte; then the corrected recipe built again into another directory, which must give the same SHA-256, since that hash is in the cache key of every test of `ci.yaml`'s `test-x86_64` legs|
|`helpers`|the three C helpers, compiled with the runner's gcc, the overlay, and the frozen test environment|
|`mechanics`|the mechanics-only arm: the corrected recorder in the fault mode on the disposable helper alone, with no legion kit, under the launcher, supervisor and outer tracer|
|`corrected-recorder`|on the corrected recorder, with no overlay: `TestPrepushRecorderRequiresAbsoluteTool`, `TestPushStepRecorderRecordsExecs`, and the two named compatibility checks, the served-destination case and `TestPushStepRunsNothingForALocalPush/jj_git_push/a_push_by_path_to_the_listed_local_repository`|
|`arms`|with the overlay: the kill-only, no-fault baseline on the base recorder, one base fault arm and one corrected fault arm, each `go test -json -count=1 -timeout 20m -overlay <overlay> -run '^TestPushStepTrustsNoUnlistedDestination$/^jj_git_push$/^a_served_repository_the_role_lists_itself$' ./internal/leakguard`|
|`stop-gate`|the frozen inputs unchanged, then each condition below|

The stop gate ends the run non-zero and prints a `STOP <condition>: <detail>` line for each condition that failed:

- `missing facility`: a tool, a build, the notification listener or a pidfd the run could not get; the mechanics-only arm's launcher did not exit 0; or a check on the corrected recorder did not pass whole.

- `missing witness`: no launch selected the disposable child's query, or several did; the outer tracer wrote no completed line of that query with the return its mode injects or lets through; no `SIGKILL` followed that line; or, in the base fault arm, the outer tracer shows no real `PTRACE_LISTEN` of the child returning `EIO`.

- `helper-induced failure`: the helper's child did not die of the supervisor's `SIGKILL`, or the no-fault baseline did not pass whole.

- `equal failure across arms` and `arms not distinguished`: the corrected fault arm failed as the base did, or the base fault arm did not fail.

- `base arm failed another way`: no failure at the original destination assertion, `r.landed`'s `the push exited <exit>, want it to reach its destination` at the line of `untouched(t, without)`, found in the source and not taken as a fixed line number; an exit other than `1` or `-1` there; or no `ptrace(PTRACE_LISTEN,pid:<child>,sig:0): Input/output error` from the base recorder.

A base fault arm qualifies with the witness, the real kernel `PTRACE_LISTEN` `EIO` and the consumer's own failure at that assertion; a corrected fault arm with the witness and a whole pass, which holds the destination, its refs, `noStep`, no sentinel, `leftOf` and `samePrograms`.
The base arm's push exit counts as `1`, strace 6.8's exit after the failed `PTRACE_LISTEN` ([strace/strace#433](https://github.com/strace/strace/issues/433)), or `-1`, the rig's exit for a push it kills at its five-minute bound; the run records the code it observed.
A failed gate is never retried with the same inputs: the method changes first, on a new head.

`PREPUSH_STRACE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, `revisions.env` (`HEAD`, the hosted run's head and `BASE_DIR`), `base-to-head.diff`, both recorders with their commands, logs, standard output, `install-identity.json` and `sha256.txt`, the helpers with their build commands and SHA-256, the overlay and its one-line diff, `test-environment.env`, `frozen.sha256` and its check, and under `runs/<name>/` each command, native `go test -json` stream (`events.jsonl`), standard error, exit status and time, each launch's `launcher.log`, `supervisor.log` and `outer.trace`, and the helper's wait status, with the gate's own `stage1-result.json`.
The inner recorder's diagnostics are the push's own output, which the rig logs into each stream; the mechanics-only arm keeps them in `runs/mechanics/inner.stderr`.
