# Captured GitHub group runs

Three runs of `.github/workflows/ci.yaml` on the merge bot's staging push, read on 2026-12-20 and cut to the files and fields that `LoadNative` reads.
`FetchNative` writes the same layout from GitHub's API, each file whole.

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
- `ci-rows-<job>-<leg>/rows.jsonl`: the leg's result rows, one for each Bazel test result, cut to its `run.id`, `invocation.run`, `result.label` and `input_key`, which give each target row its key. The artifact `ci-rows-<job>-<leg>` holds the file under a directory of its own name, as `ci-test-results report` writes it in a leg of `ci.yaml` that keeps its compact execution log (cybermonklabs/legion#11279).
- `untouched-verdict.txt`: the verdict of ci-ok's step "Judge the failed test legs against the group's change", read from the `UNTOUCHED:` line of the same attempt's ci-ok job log, where the step ran.

These runs' legs kept no compact execution log and no result rows. Each `ci-rows-<job>-<leg>/rows.jsonl` here is written, not captured: one row for each target of the leg's `bep.json`, of the leg's ordinary run, with a made-up key, the SHA-256 of `<run> <job>-<leg> <label>`. A captured group run with rows replaces them once a leg of a group run keeps its rows.

`../producer-rows/ci-rows-test-x86_64-<n>/rows.jsonl` is what the result reader itself wrote: `ci-test-results report` of cybermonklabs/legion#11279's head `a48094a5`, with `--metadata` naming run 424242, over one leg directory each, made from the captured Bazel invocations `tools/bazelci/testdata/bazel/{sharded,flaky,action-cache-hit,remote-hit,failure}`. Those rows are whole, as the reader writes them.

ci-ok's browser row accounting is read from the conclusion of its step "Account for every browser target's rows", so no browser output is kept.
