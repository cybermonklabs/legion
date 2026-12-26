# Captured GitHub runs

## Runs with ci-ok

These staging pushes keep the jobs and artifacts needed to compare each leg.

| Run | Head | ci-ok | Why it is here |
| --- | --- | --- | --- |
| [50503770135](https://github.com/cybermonklabs/legion/actions/runs/50503770135) | `dbbeeb45` | success | The green staging of #7055 alone on main `b53a7a8d`. |
| [50559890508](https://github.com/cybermonklabs/legion/actions/runs/50559890508) | `05797409` | failure | A red group run: `test-x86_64 (12)` failed `//packages/daemon/internal/daemon:daemon_group5_test`, and ci-ok's untouched step said `fail`. |
| [50554931514](https://github.com/cybermonklabs/legion/actions/runs/50554931514) | `af18c513` | success | A green run whose seven `test-browser` legs ran 22 browser targets. |

Each run's directory holds:

- `run.json`: the run's `id`, `run_attempt`, `event`, `head_branch`, `head_sha` and `conclusion` (`GET /repos/cybermonklabs/legion/actions/runs/<id>`).
- `jobs.json`: each job of the run's own attempt (`run.json`'s `run_attempt`, 1 for each run here) with its `name`, `conclusion` and each step's `name` and `conclusion` (`GET .../actions/runs/<id>/attempts/<run_attempt>/jobs`), since a merge group's later attempt is judged by its own jobs.
- `ci.yaml`: `.github/workflows/ci.yaml` at the run's head, with links to deleted notes removed; it labels the run's steps (`git show <head>:.github/workflows/ci.yaml`).
- `ci-targets/selection.json`: the `ci-targets` artifact's selection cut to `complete`, `route`, `head_sha` and each leg's `labels` and `docker`.
- `bazel-bep-<job>-<leg>/ordinary/bep.json`: the leg's build events cut to each `testSummary` event's id and overall status, which give each target row its status. Each leg's verdict is the conclusion of its own "Judge this leg" step in `jobs.json`, so no build event is read for it.
- `bazel-bep-<job>-<leg>/ordinary/test-results.jsonl`: each test result's `id.label` and `execution`, which say whether a target executed or a cache served it.
- `untouched-verdict.txt`: the verdict of ci-ok's step "Judge the failed test legs against the group's change", read from the `UNTOUCHED:` line of ci-ok's job log, where the step ran.

The GitHub legs upload no compact execution log, so no file here holds a target's input key. ci-ok's browser row accounting is read from the conclusion of its step "Account for every browser target's rows", so no browser output is kept.

## Runs with only ci

[Run 50944622511](https://github.com/cybermonklabs/legion/actions/runs/50944622511) has one completed job, `ci`, whose `Build and test` step failed.
Its directory projects that run's metadata and job steps and the job and step names from `ci.yaml` at `7cce7e776e7c22138159ad387142005e4ea56dd0`; the projection keeps no shell bodies.
The run's `bazel-bep/bep.json` records a `build` that aborted with `OUT_OF_MEMORY`, not a finished test invocation.
The fixture keeps only the event kinds and abort reason: it does not represent a complete Bazel event stream or supply any test results.

The one-job layout has no `ci-targets` selection, leg artifacts, or untouched verdict.
The comparison reports only the overall verdict; an absent or incomplete `bazel-bep/bep.json` cannot support a green result.
To replay the complete downloaded artifact instead of its projection, set `LEGION_NATIVE_CI_BEP` to the absolute path of the downloaded `bep.json` when running `TestNativeLoadsCapturedSingleJobCI`.
