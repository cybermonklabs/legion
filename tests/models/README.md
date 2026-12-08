# Formal models

Each model has one directory, a README, native checker steps and matching spec checks.
The shared workflow is `.github/workflows/ci-job-models.yaml`.
Large schedules use ordinary native steps in `.github/ci/model-checks.yaml`.
Hosted matrix legs and build Jobs execute those same definitions through the shared step executor.
No model keeps a private checker script or a second runner.

| Model | Kind | Directory | Fast caller | Deep execution |
| --- | --- | --- | --- | --- |
| fixture | Quint | `tests/models/fixture` | `model-fixture` | `fixture-simulate`, `fixture-tlc` |
| airlock | Lean | `packages/envoy/internal/cipher/proxyrules/lean` | `model-airlock` | `airlock-fuzz` |
| merge-window | Quint | `tests/models/merge-window` | `model-merge-window`, 43 independent five-minute matrix legs | GitHub legs and scheduled per-row build Jobs |

## Run a model

Install the pinned tools from the repository root.
Keep installs and caches under your own `$TMPDIR` on a shared machine.

```bash
tool_settings=$(bash .github/actions/install-model-tools/install.sh "$TMPDIR/model-tools") && {
  while IFS= read -r setting; do export "$setting"; done <<< "$tool_settings"
  export PATH="${QUINT%/*}:$PATH"
}
```

The installer checks each archive against `.github/ci-tools.yaml`.
It installs Quint and its pinned Rust evaluator without allowing an unchecked evaluator download.
For TLC or Apalache, add `--java` before the tools directory.
Run Java only in CI or a build Job, never in the issue pod.
Export `PATH="$JAVA_HOME/bin:$PATH"` after the Java install.

A Lean model uses the pinned elan installer and its committed `lean-toolchain`:

```bash
bash .github/actions/install-elan/install.sh "$TMPDIR/elan"
export ELAN_HOME="$TMPDIR/elan" PATH="$TMPDIR/elan/bin:$PATH"
```

A matching installed-row marker counts only when elan answers that row's version.
An install preserves toolchains already in the elan home.

Set `RUNNER_TEMP` to a scratch directory before a native check.
The model's README gives the commands and their working directory.
Run a multi-line step with `bash -e -o pipefail`, as CI does.
The merge-window model's complete commands and old-row mapping are in [native-checks.md](merge-window/native-checks.md).

## Shared Quint commands

`.github/scripts/quint-check.sh` is the one Quint checker wrapper.
Its header defines every argument and result.

- `typecheck FILE [--main MODULE]` runs Quint's typechecker.
- `test FILE --samples N [--seed SEED] [--main MODULE]` runs the model's own tests with the Rust backend.
- `hold FILE --samples N --steps N PROPERTY...` completes a bounded sample of the named invariants.
- `violate FILE --samples N --steps N PROPERTY` must find the property's actual counterexample.
  A witness uses `not(witness)`.
  A completed sample without a trace decides no existence claim.
- `tlc hold|violation FILE TRACE PROPERTY...` runs TLC directly on Quint's TLA+ translation.
  `--temporal` places the property alone in `PROPERTY`, without an `INVARIANT` line.
  A witness can use `not(witness)` as the one violation expression.
- `verify hold|violation FILE PROPERTY --steps N --heap SIZE --timeout SECONDS` runs bounded Apalache verification.
  Zero steps is a real bound, not an absent value.
  Only a complete verifying-stage result for that invariant can decide the check.
  Deadlocks, empty or truncated output and tool errors decide nothing.

Execution commands accept `--main`, `--init` and `--step` where those selectors apply.
Defaults remain the filename's module, `init` and `step`.
Quint compiles those actions into `q_init` and `q_step`, which the TLC wrapper actually uses.
The translation cache includes model text, module, initializer, step, invariant and pinned backend.
Each translation or bounded verification owns its Apalache server and stops its process group before returning.
A later TLC command cannot inherit a large verification JVM.

`--timeout` bounds the checker command.
`--transpile-timeout` separately bounds TLC's translation.
An Apalache duration includes server start, verification and server stop.
The script prints each simulator seed and retains violation traces under `$RUNNER_TEMP/traces`.
Deep seeds are new per command and survive continuation of that command.
A clean simulation is sample evidence, never exhaustive proof.

## Native check declarations and results

A check step has the literal ID `check-<check id>`.
Its matching `.dispatch/spec/models.yaml` node has runner `models` and selector `<model> <check id>`.
Each native job ends with `.github/scripts/model-outcomes.sh` and `.github/actions/dispatch-results`.
The outcomes census fails an executed undeclared step or a declared check without a step.
A missing step is also reported as `could_not_run`.
A hosted native leg's outcomes step reads the declarations that the step executor wrote from the same checkout before its first step.
A fixture or airlock job has no such file, and its outcomes step builds `spec-check` to read them.

`python3 .github/scripts/model-jobs.py placement --model <model>` is a model's placement control, and merge-window runs it as a fast leg of its own.
It reads the native step file, the caller workflow and `.dispatch/spec`, and writes a typed pass or fail.
It fails, and names each missing registration, where the model lacks any of these:

- its directory under `tests/models`, or a model file that a step names;
- its README;
- a Bazel unit of its fast job that names the job's steps target and a code target outside `.github` and `tests/models`;
- the five-minute fast-job bound, a deep row's bound, or an explicit bound of a checker command;
- a property step;
- a fast step for each patch under `faults/`, after an unpatched baseline of the same row;
- one check of `.dispatch/spec` for each step, and one step for each check.

Native checkers write `verdict=pass`, `fail` or `none`, with a typed `result_kind`.
An undecided check writes `none` and exits nonzero.
The outcomes script maps `none` to `could_not_run`, never to a property failure or a pass.
Skipped and cancelled steps remain non-passing.
A property counterexample, tool/build failure, timeout, missing result and missing baseline retain distinct result kinds.

A fault requires passing unpatched results from its own row and run before its patch is applied.
The patch is reversed when the command returns.
Each declared observation keeps its stage and exact selectors.
A permitted co-violation records `observed` or `not_observed` and its reason.
The complete-matrix aggregate requires the primary detection and every observation.
An absent, failed or unfinished component supplies no passing baseline.

Go comparisons run `bazel test --config=ci` on their real `go_test_part` target.
An in-bound `.github/actions/bazel-test` step with `command: build` uses the same target and compilation configuration.
The existing cache filler therefore saves compiled actions, not only repository downloads.
A fault's changed source can require new compilation.
No test result is reused and no compilation happens outside the five-minute fast leg.
The native command appends the exact `-test.run` selector, rather than relying on `--test_filter` alone.
It reads `test.xml` and `test.log` from the `testResult` event of its own invocation's Build Event Protocol file.
`.bazelrc` sets `--symlink_prefix=/`, so no `bazel-testlogs` link exists in the workspace to guess.
A fault detection needs the named test's complete failure frame and package end, not a build failure, panic or unavailable comparison.
Another target's result, a retried or cached attempt and an event file without its last message give no result.
The step executor gives each row's Go steps one absolute trace directory of that run of that row, through `LEGION_TEST_MODEL_TRACE_CACHE`.
The test inherits it and may write it inside Bazel's sandbox, so the row's baseline and faults reuse one fully decoded trace set.
It holds traces, never a comparison result.

## Deep parts

The GitHub deep parts run in `formal-models-deep` on the daily schedule and on an explicit deep dispatch.
They never hold a merge.
A GitHub-compatible part has a timeout of at most 360 minutes.
A dispatch's `formal-models-models` names the models whose parts run, and an empty value runs every model's parts.
The merge-window parts enter the matrix only when the model is selected.

```bash
gh workflow run ci.yaml --ref '<branch>' -f formal-models-deep=true -f formal-models-models='merge-window'
```

Build rows carry `route: build` in `.github/ci/model-checks.yaml`.
The standalone scheduled workflow submits them as build Jobs rather than placing them in the hosted matrix.
The step file contains literal commands and normal step environments, not the deleted properties/faults manifest language.
Each merge-window exhaustive row retains its old selector group, fault baselines and observations.
The 24 induction-derived holds each require their initial-state proof, all seven step proofs and their own implication.
Shared components execute once within that row.
No aggregate reads a sibling row's pass.

## Scheduled deep Jobs

`.github/workflows/formal-models-deep-jobs.yaml` enrolls daily at 05:17 UTC and reconciles hourly at minute 47.
Its submitting job stays in that file and grants `id-token: write`.
It calls no reusable workflow and selects no GitHub Environment.
The deployment's Google identity continues to require that workflow at `refs/heads/main` with matching workflow and job-workflow identities.
An off-main token must still be refused by Google.
No live identity exchange, submission, continuation or off-main refusal is claimed by this migration.

The nine required repository variables remain:

- `FORMAL_MODELS_DEEP_WIF_PROVIDER`
- `FORMAL_MODELS_DEEP_SERVICE_ACCOUNT`
- `FORMAL_MODELS_DEEP_MANAGER_PROJECT`
- `FORMAL_MODELS_DEEP_MANAGER_LOCATION`
- `FORMAL_MODELS_DEEP_MANAGER_CLUSTER`
- `FORMAL_MODELS_DEEP_NAMESPACE`
- `FORMAL_MODELS_DEEP_COMPUTE_CLASS`
- `FORMAL_MODELS_DEEP_JOB_SERVICE_ACCOUNT`
- `FORMAL_MODELS_DEEP_CHECKPOINT_BUCKET`

All private values remain required runtime inputs.
The shared submitter is `.github/scripts/model-jobs.py reconcile`.
Missing inputs fail before authentication.
It exchanges the job's OIDC token through STS and IAM Credentials with cloud-platform and userinfo.email scopes.
It trusts the discovered GKE CA and uses only Jobs and read-only object APIs.
It follows both APIs' continuation tokens.
No GitHub token or stored credential enters a proof Job or its Secret.

The measured storage input moved unchanged to `.github/scripts/model-deep-storage.json`.
Its quantity is `32Gi`, its sampled scratch peak is 16,363,884,544 bytes, and its margin is 17,995,853,824 bytes.
The file retains the query, completed Job names and sampling limitations.
This measurement is not a bound on every row and proves no model property.
A missing quantity prevents submission.

Each Job requests the row's eight CPUs and largest declared JVM heap plus 2,049 MiB.
The Job and pod have the original cumulative row deadline plus 1,800 seconds of setup, capped at 86,400 seconds per invocation.
The native map gives every row's bound and heap.
The manager's server dry run must return `kueue.x-k8s.io/multikueue` before creation.
A queued or suspended Job remains active and is never duplicated.
A refusal stops that row's route and is reported without a fallback.

## Continuation

Each row mounts its own checkpoint directory under `<prefix>/<model>/<commit>/<row slug>`.
`row.json` checks the model, depth, row and commit identity.
Before installation or fetch, the Job atomically writes `started.json` with that identity and a UTC `Written` timestamp.
A failed start write stops bootstrap.

Every TLC command uses `-checkpoint` and recovers the last complete generation with `-recover`.
After TLC reports a completed checkpoint, the supervisor stops the checker process group while copying it.
It publishes the new `checkpoint.json` only after the copy and then removes the previous generation.
The recovery key includes the actual TLA+, wrapper config, source selectors and check identity.
A Job's own time reserves a minute plus twice the longest checkpoint copy measured in that invocation.

Every attempt records prepaid runtime credit before the checker starts.
The first credit covers at most ten minutes of the unused bound.
Renewals occur every minute.
An independent guard stops the process group before its last acknowledged credit expires, even if a store write stalls.
A late write cannot revive that process.
A closed attempt records measured time and replaces only its own credit.
An interrupted attempt without a closed record spends its recorded credit instead.
A fresh Job cannot reset the bound.
Time between Jobs does not count.
An Apalache check or simulation starts only when the invocation has time for its entire remaining bound.

A completed command writes `done.json` before checkpoint cleanup.
The store retains `done.json`, `checkpoint.json` and the ledger.
Cleanup failure is diagnostic and does not change a completed result.
Only complete checker outputs are replayed within continuations of that row and source.
This is continuation accounting, not a cross-run test-result cache.

Each invocation writes a durable `outcome.json` with identity, `Status`, `ExitCode`, ordered `Rows` and `Written`.
`pass` alone establishes success.
`fail`, `noresult` and `notrun` are terminal non-passing outcomes.
`continues` requests another invocation.
A checker stop that leaves unused row credit, after a Job deadline, a stalled credit store or an interruption, is `continues`.
Only an exhausted row bound gives a terminal timeout.
That includes an initial credit write that loses the whole remaining bound, and a remaining bound within the 0.1-second acknowledgement guard.
A checker that never starts closes its credit epoch with the measured time.
A stop during a long checkpoint copy keeps its cause, and recovery uses the last complete generation.
A done receipt is written before cleanup, which skips generations while a copy is in flight; a replay of the receipt removes them.
A missing outcome, unknown status, unreadable record, identity mismatch or start newer than the outcome requires operator action.
An ended Job newer than its outcome cannot inherit that outcome.
The submitter deletes only matching ended Jobs after reading coherent durable evidence and retaining their actual manager-API Job records.
Each delete uses `propagationPolicy: Background`.
It retains the 86,400-second Job TTL.
It never deletes active Jobs or uses Job completion alone as proof.

## Reporting checked commits

The shared results action accepts `job-results` for the standalone deep workflow.
The tested commit comes only from the retained manager Job's full commit annotation.
Its actual name and UID remain bound to the row outcome.
The worker records its checked HEAD, which must agree with that Job annotation.
Neither the submitter's newer HEAD nor a workflow-dispatch commit input supplies the reported subject.

Before retiring a Job, the workflow publishes its minimal non-private API record through the standard Actions artifact mechanism.
It restores the newest snapshot only after verifying its repository, workflow path, allowed event and run identity.
GitHub's `head_branch` is a short name that a tag can share.
So the snapshot's run commit must also compare as behind or identical to the fully qualified default-branch ref.
It downloads that exact artifact ID from that run.
A corrupt, expired or unreadable newest authorized snapshot fails, without an older or empty fallback.
Two exact workflow-specific snapshot names preserve the selected archive while a replacement is uploaded.
A failed publication leaves unarchived Jobs untouched.
The archive excludes Job configuration, namespace, bucket, account, environment and logs.

Each tick reports only the newest record of each row and commit, and only its checks that Dispatch has not stored.
It reports before the archive.
A check becomes acknowledged only when its result line names the record's commit, exit 0 and a stored result ID.
Those acknowledgements are separate snapshot files beside the immutable Job records.
A failed, unknown or partial write stays pending for a later tick, also after its Job retires.
A commit whose catalog rows all have terminal, fully acknowledged records and no Job is marked settled and not read again.

Dispatch authorizes the older subject only for `.github/workflows/formal-models-deep-jobs.yaml` on the repository's default branch.
GitHub must prove that the checked commit is an ancestor of the authenticated reporting run's commit.
Ordinary CI retains its current commit binding and workflow restrictions.
The stored subject is the checked commit, while the existing attestation run fields retain the reporting run.
The response shape is unchanged.

Production reporting requires the updated Dispatch server and the existing `DISPATCH_RESULTS` configuration.
A manual deep run needs `tailnet.workflow_dispatch.client_id` and `tailnet.workflow_dispatch.audience`.
The action does not substitute a schedule identity for that event.
The configured federated identity must admit this standalone workflow on the default branch.
Missing settings fail by name.
No live publication, identity exchange, submission, continuation, off-main refusal or passing proof is claimed here.
