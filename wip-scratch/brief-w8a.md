# W8a: the second paths and their guard (decisions D4, D6 as changed by D12)

## Target

Plan item W8a (plan-v13.md, "W8a. The second paths"), with section 4.4's rows for the step display names, the guard's output `cut` and the callers' permissions, as changed by decision D12 below.
Files in scope: `ci-job-dispatch-two-builds.yaml` (its two jobs' first checkout, guard, cleanup and second checkout), `dispatch-browser.yaml` (each first `actions/download-artifact` read that `dispatch-browser-fetch-artifact.sh` reads again: `binaries` and `dashboard` in `shard` and `alone`, `dashboard` in `multiprocess`, `embedder` and `visual`; the `container.volumes` of `shard` and `alone`), a new `.github/scripts/first-try-cut.sh`, `.github/ci-notes/dispatch-browser.md` and the comment above the two-builds checkout, the reading's alias table in `step-limits.py` (the renamed first steps), `step-limits.py pairs` and its cases in `step-limits.test.sh`, `setup-fetch.test.sh`'s guard cases, the gates whose subjects change.

## Decision D12 (dispatch://INFRA-7846/comment/81c9c364-bb7d-48a5-8670-6c2f47853fcb, with the measurement dispatch://INFRA-7846/comment/92d04ab5-b64b-4a32-8b65-85288af597b5)

GitHub publishes a job's annotations only when the job ends, so the guard does not read the annotations API. It reads the runner's own record of the job on the runner's disk, which holds the timeout line while the job runs:

- The runner's directory is that of the running `Runner.Worker` process (`readlink /proc/<pid>/exe` gives `<runner dir>/bin/Runner.Worker`; on GitHub's `ubuntu-24.04` it was `/home/runner/actions-runner/cached/2.338.2`). Find it from the process, never from a version written in a file. In a container job, the runner's processes are not visible: there the guard reads the mounted runner directory (below) and finds `cached/*/_diag` under it.
- The record is the runner's trace `<runner dir>/_diag/Worker_*.log`, which the runner keeps until the job ends. It held, as a JSON string, `"The action 'Sleep past its limit, first try' has timed out after 1 minutes."` within 0.1 s of the timeout. (The page files of `_diag/pages/` hold the same `##[error]` line, but the runner uploads and then deletes them, so do not depend on them.)
- The guard writes `cut=true` to `$GITHUB_OUTPUT` only when that record holds the exact sentence `The action '<the first step's display name>' has timed out after <N> minutes.` with `<N>` the first step's own `timeout-minutes`, as a whole JSON string. Otherwise it prints that the first step ended on an answer that a retry to the same source cannot change, and fails the job. If it finds no runner directory or no trace, it fails the job with a message that names what it could not read, and writes no cut.
- The guard's own step text must not hold that whole sentence for any name (the runner's trace holds each step's script text): pass the display name and the minutes as arguments and build the sentence at run time.
- So the guard needs no `gh`, no `checks: read` and no `job.check_run_id`. The `shard` and `alone` jobs, which run in the browser image, mount the runner's directory read-only with `container.volumes` (`- /home/runner/actions-runner:/home/runner/actions-runner:ro`), in place of D9's `/usr/bin/gh` mount; no caller's `permissions` change.
- The guard is `.github/scripts/first-try-cut.sh <display name> <minutes>` in the jobs that have a checkout (the browser jobs). In the two-builds jobs, where it runs before any checkout, the same read is written in the step itself (a few lines; keep it the same rule).
- Each guarded first step gets a display name no other step of its job has: `Download the binaries, first read`, `Download the dashboard, first read`, `Check out the change, first try`. The second path, and in two-builds the step that ends the git processes before it, run on `if: steps.<guard>.outputs.cut == 'true'`; the guard runs on `if: steps.<first>.outcome != 'success'`.

## `pairs`

`step-limits.py pairs` lists each pair (the 2 checkouts and the 7 reads with the first step's display name and limit, the guard and the name and limit it looks for, and the second path's limit) and each install step of `ci-job-tool-fallback.yaml` and `ci-job-tool-fallback-arm.yaml` with its limit and what reads its outcome. It fails on a second path to the same source that runs on the first step's outcome alone, on a guard whose name or limit is not its first step's, on a guarded first step whose display name another step of its job has, and on a guard in a job with a `container:` that does not mount the runner's directory. (The plan's permission case is gone with the API read.) The limits themselves come in W9: until then `pairs` prints `none` for a missing limit and fails on it only under a flag, or as you judge, so it passes once W9 lands; say which.

## Cases

- `step-limits.test.sh`: "pairs lists the 2 second checkouts and the 7 second reads", "pairs lists each tool-fallback install with what reads its outcome", "a second path on outcome alone fails pairs" (`c49a397a`'s files name all 9), "a guard whose step name or limit is not its first step's fails pairs", "two guarded first steps with one display name fail pairs", "a guard in a container job with no runner mount fails pairs".
- `setup-fetch.test.sh`, against a stand-in runner directory with a `bin/Runner.Worker` and a `_diag/Worker_*.log` holding real lines (copy the line shapes from the job log `/legion/scratch/tmp/infra7846-impl.NH1miS/fixtures/scratch3-145183092049.log`, lines 89-93): "first-try-cut.sh writes cut only on the timeout line of its own first step" (a timeout line of another step, one of another limit, no timeout line, and its own line), "first-try-cut.sh fails naming what it could not read when it finds no runner directory", "a binaries read that timed out and recovered gives the dashboard's permanent refusal no cut" (the trace holds the binaries' line; the dashboard guard writes no cut and its second read makes zero requests).

## Acceptance

- The cases above pass by name; `step-limits.py pairs` at the working tree lists the 9 pairs and the tool-fallback installs; paste it.
- The shared context's checks pass.
