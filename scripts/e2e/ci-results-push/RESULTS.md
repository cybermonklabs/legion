# CI results live push probe — results

To record a live run of `scripts/e2e/ci-results-push.sh --project <KEY> <scenario>`:

1. Copy each `row:` line into the table below.

2. Below the table, name the scenario and run.

3. Copy each `read: refused, <code>: <reason>`, `step summary:` and `deep-pass corpus restore:` line below that heading.

The table contains refusal codes but not their reasons.
The copied lines retain the complete reasons, summary observations and restored corpus size.
The models command writes identical Markdown to the job log and step summary (`tools/models/internal/report/report.go`, `Run.WriteSummary`).
The driver reads the log copy because GitHub provides no step-summary API.

| scenario | run | attempt | conclusion | Dispatch's read | results | log check |
| --- | --- | --- | --- | --- | --- | --- |
| leak-planted | 47647671254 | 1 | success | refused, CALLER_SHAPE_REFUSED | none | control: 3 of 3 planted hits in the log, 3 of 3 in its archive, 1 of 1 planted step among its jobs' steps |
| branch-workflow | 47650031712 | 1 | success | refused, CALL_NOT_MAINS | none | 0 hits in 624 lines of the log, 15 files of its archive and 13 steps of its jobs |
| fail-one | 47650028268 | 1 | failure | recorded, 3 results | probe-ci-results-kind-string fail, probe-ci-results-git-kind pass, probe-ci-results-file-kind pass | 0 hits in 622 lines of the log, 14 files of its archive and 13 steps of its jobs |
| pass | 47650815356 | 1 | success | recorded, 3 results | probe-ci-results-kind-string pass, probe-ci-results-git-kind pass, probe-ci-results-file-kind pass | 0 hits in 608 lines of the log, 15 files of its archive and 13 steps of its jobs |
| skip-one | 47652450677 | 1 | success | recorded, 2 results | probe-ci-results-git-kind pass, probe-ci-results-file-kind pass | 0 hits in 617 lines of the log, 15 files of its archive and 13 steps of its jobs |
| delete-one | 47654760469 | 1 | success | recorded, 2 results | probe-ci-results-git-kind pass, probe-ci-results-file-kind pass | 0 hits in 609 lines of the log, 15 files of its archive and 13 steps of its jobs |
| caller-two-jobs | 47656103040 | 1 | success | refused, CALLER_SHAPE_REFUSED | none | 0 hits in 636 lines of the log, 20 files of its archive and 16 steps of its jobs |
| debug-rerun | 47661359596 | 1 | success | recorded, 3 results | probe-ci-results-kind-string pass, probe-ci-results-git-kind pass, probe-ci-results-file-kind pass | 0 hits in 624 lines of the log, 15 files of its archive and 13 steps of its jobs |
| debug-rerun | 47661359596 | 2 | success | recorded, 3 results | probe-ci-results-kind-string pass, probe-ci-results-git-kind pass, probe-ci-results-file-kind pass | 0 hits in 95736 lines of the log, 17 files of its archive and 13 steps of its jobs |
| cancel | 47664693909 | 1 | cancelled | refused, ARTIFACT_MISSING | none | 0 hits in 125 lines of the log, 6 files of its archive and 11 steps of its jobs |

## leak-planted: run 47647671254

[GitHub run](https://github.com/cybermonklabs/legion/actions/runs/47647671254), probe commit `61593894f9ad7ad1e4ed66b58c1af7a8f0a8c9a9`, driver revision `d34d24d2`.
The later remote-target and cleanup fixes do not change the log check or refusal expectations.

```text
read: refused, CALLER_SHAPE_REFUSED: .github/workflows/ci-results-push.yaml of cybermonklabs/legion at 61593894f9ad7ad1e4ed66b58c1af7a8f0a8c9a9, the caller push run 47647671254 ran, holds 2 jobs ("ci-results", "leak-planted"). Dispatch requires one job with permissions: {contents: read}, uses: cybermonklabs/legion/.github/workflows/ci-results.yaml@main and optionally with: {depth: ci | deep}, with no other keys.
scenario leak-planted: PASS
```

## branch-workflow: run 47650031712

[GitHub run](https://github.com/cybermonklabs/legion/actions/runs/47650031712), probe commit `a0d5e8db23199ab9bc43f16d1fece1b355ed613c`, driver revision `ab3c8def`.

```text
read: refused, CALL_NOT_MAINS: push run 47650031712 called "cybermonklabs/legion/.github/workflows/ci-results.yaml@a0d5e8db23199ab9bc43f16d1fece1b355ed613c" at the ref "refs/heads/probe/ci-results-20261206T123318Z-10879" and the commit "a0d5e8db23199ab9bc43f16d1fece1b355ed613c", and a push run's results are recorded only where it called cybermonklabs/legion/.github/workflows/ci-results.yaml at refs/heads/main, at a commit, whose jobs ran
scenario branch-workflow: PASS
```

## caller-two-jobs: run 47656103040

[GitHub run](https://github.com/cybermonklabs/legion/actions/runs/47656103040), probe commit `4673fe9b40d8bc18a9fb7548446d9a9545de2665`, driver revision `b3e7ea0b`.

```text
read: refused, CALLER_SHAPE_REFUSED: .github/workflows/ci-results-push.yaml of cybermonklabs/legion at 4673fe9b40d8bc18a9fb7548446d9a9545de2665, the caller push run 47656103040 ran, holds 2 jobs ("ci-results", "second"). Dispatch requires one job with permissions: {contents: read}, uses: cybermonklabs/legion/.github/workflows/ci-results.yaml@main and optionally with: {depth: ci | deep}, with no other keys.
scenario caller-two-jobs: PASS
```

## cancel: run 47664693909

[GitHub run](https://github.com/cybermonklabs/legion/actions/runs/47664693909), probe commit `40b7447f460a5796344fff2b4938217b2f4c71cb`, driver revision `f069ce61`.

```text
read: refused, ARTIFACT_MISSING: GitHub lists no artifact spec-report--go-checks--1 of attempt 1 of run 47664693909, the report job "ci-results / go-checks" (check run 146129885639) uploads for the checks of the spec files that name it
scenario cancel: PASS
```

## debug-rerun: run 47661359596

[GitHub run](https://github.com/cybermonklabs/legion/actions/runs/47661359596), probe commit `b7e060bfaf88c7079c51f33834a3e52b77c4790f`, driver revision `f069ce61`.
Attempt 2's results list beside attempt 1's, each attempt's three rows kept.
Attempt 2 is the debug attempt, and its log check passed.
In debug mode the check is `UNKNOWN` unless the log and the archive hold a `Set output count = <n>` debug line and the runner diagnostic logs hold a `Job message:` line (`log_check` in `ci-results-push.sh`).
GitHub puts those diagnostic logs in a zip nested in the attempt's archive.
The earlier run 47657253016 at `b3e7ea0b` recorded both attempts too, but that driver did not unpack the nested zip, so its check of attempt 2 read `UNKNOWN: the walk read no runner-diagnostic-logs file`.

## Driver revisions

- `fail-one` and `branch-workflow` ran at `ab3c8def`.

- `pass`, `skip-one`, `delete-one` and `caller-two-jobs` ran at `b3e7ea0b`.
  From `ab3c8def` it changes only the wait of `cancel`, which these scenarios do not call.

- `debug-rerun` and `cancel` ran at `f069ce61`.
  From `b3e7ea0b` it changes only the unpacking of zips nested in an archive, and no normal attempt's archive holds one.
