# Captured GitHub group runs

Three runs of `.github/workflows/ci.yaml` on the merge bot's staging push, read on 2026-12-20 and trimmed to what `LoadNative`, `NativeVerdict` and `CompareGroup` read.

| Run | Head | ci-ok | Why it is here |
| --- | --- | --- | --- |
| [50503770135](https://github.com/cybermonklabs/legion/actions/runs/50503770135) | `dbbeeb45` | success | The green staging of #7055 alone on main `b53a7a8d`. |
| [50559890508](https://github.com/cybermonklabs/legion/actions/runs/50559890508) | `05797409` | failure | A red group run: `test-x86_64 (12)` failed `//packages/daemon/internal/daemon:daemon_group5_test`, its failed-target file is `bazel-failed-156008289882`, and ci-ok's untouched step said `fail`. |
| [50554931514](https://github.com/cybermonklabs/legion/actions/runs/50554931514) | `af18c513` | success | A green run whose seven `test-browser` legs ran 22 browser targets. |

Each run's directory holds:

- `run.json`: the run's `id`, `run_attempt`, `event`, `head_branch`, `head_sha` and `conclusion` (`GET /repos/cybermonklabs/legion/actions/runs/<id>`).
- `jobs.json`: each job of attempt 1 with its `name`, `conclusion` and each step's `name` and `conclusion` (`GET .../actions/runs/<id>/attempts/1/jobs`).
- `ci.yaml`: `.github/workflows/ci.yaml` at the run's head, which labels the run's steps (`git show <head>:.github/workflows/ci.yaml`).
- `ci-targets/`: the `ci-targets` artifact's `selection.json`, `browser-expected.json`, `ci-executed.json` and `base.txt`, whole.
- `bazel-bep-<job>-<leg>/`: each leg artifact's `empty-part` where it has one, `ordinary/test-results.jsonl` whole, and `ordinary/bep.json` cut to the events the leg's verdict reads: `started` (its command), each `testResult` (its id, status and cache facts), each `testSummary` (its id, overall status and cached count), `buildFinished` (its exit code), and the event marked `lastMessage`. A test-browser leg also keeps, for each target, `ordinary/testlogs/<package>/<target>/test.outputs/rows/*` whole, and each `blob-report/*.zip` as an empty file: the row accounting reads only that the report exists.
- `bazel-failed-<check run id>/failed-targets.json`: the failed-target file's `version`, `complete`, `reason` and each target's `label` and `status`, without the input lists.
- `untouched-verdict.txt`: the verdict of ci-ok's step "Judge the failed test legs against the group's change", read from the `UNTOUCHED:` line of ci-ok's job log, where the step ran.

The GitHub legs upload no compact execution log, so no file here holds a target's input key.
