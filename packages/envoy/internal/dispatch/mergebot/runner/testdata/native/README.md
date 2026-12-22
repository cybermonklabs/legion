# Captured GitHub group runs

Three runs of `.github/workflows/ci.yaml` on the merge bot's staging push, read on 2026-12-20 and cut to the files and fields that `LoadNative` reads.
Retired runner labels and script paths are normalized in these test fixtures.
They preserve the outcome and relationships read by `LoadNative`, not the original bytes.

| Run | Head | ci-ok | Why it is here |
| --- | --- | --- | --- |
| [50503770135](https://github.com/cybermonklabs/legion/actions/runs/50503770135) | `dbbeeb45` | success | The green staging of #7055 alone on main `b53a7a8d`. |
| [50559890508](https://github.com/cybermonklabs/legion/actions/runs/50559890508) | `05797409` | failure | A red group run: `test-x86_64 (12)` failed `//packages/daemon/internal/daemon:daemon_group5_test`, and ci-ok's untouched step said `fail`. |
| [50554931514](https://github.com/cybermonklabs/legion/actions/runs/50554931514) | `af18c513` | success | A green run whose seven `test-browser` legs ran 22 browser targets. |

Each run's directory holds:

- `run.json`: the run's `id`, `run_attempt`, `event`, `head_branch`, `head_sha` and `conclusion` (`GET /repos/cybermonklabs/legion/actions/runs/<id>`).
- `jobs.json`: each job of the run's own attempt (`run.json`'s `run_attempt`, 1 for each run here) with its `name`, `conclusion` and each step's `name` and `conclusion` (`GET .../actions/runs/<id>/attempts/<run_attempt>/jobs`), since a merge group's later attempt is judged by its own jobs.
- `ci.yaml`: `.github/workflows/ci.yaml` at the run's head, which labels the run's steps (`git show <head>:.github/workflows/ci.yaml`).
- `ci-targets/selection.json`: the `ci-targets` artifact's selection cut to `complete`, `route`, `head_sha` and each leg's `labels` and `docker`.
- `bazel-bep-<job>-<leg>/ordinary/bep.json`: the leg's build events cut to each `testSummary` event's id and overall status, which give each target row its status. Each leg's verdict is the conclusion of its own "Judge this leg" step in `jobs.json`, so no build event is read for it.
- `bazel-bep-<job>-<leg>/ordinary/test-results.jsonl`: each test result's `id.label` and `execution`, which say whether a target executed or a cache served it.
- `untouched-verdict.txt`: the verdict of ci-ok's step "Judge the failed test legs against the group's change", read from the `UNTOUCHED:` line of ci-ok's job log, where the step ran.

The GitHub legs upload no compact execution log, so no file here holds a target's input key. ci-ok's browser row accounting is read from the conclusion of its step "Account for every browser target's rows", so no browser output is kept.
