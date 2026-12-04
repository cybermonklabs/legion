**The runner's own log on disk holds the line while the job runs.** Measured on run 47373701722 of cybermonklabs/legion#7139, runner 2.338.2 on `ubuntu-24.04`, with the same first step (`continue-on-error`, `timeout-minutes: 1`, `sleep 100`):

- Job 145183092049, on the runner: the step timed out at 16:37:23.811Z. At 16:37:23.887Z the next step found the line in two files under the runner's directory, `/home/runner/actions-runner/cached/2.338.2/_diag/`: the page of the timed-out step's log, `pages/<timeline id>_<record id>_1.log`, as the line `2026-12-04T16:37:23.8109483Z ##[error]The action 'Sleep past its limit, first try' has timed out after 1 minutes.`, and the runner's trace `Worker_20261204-163610-utc.log`, as the issue text `"The action 'Sleep past its limit, first try' has timed out after 1 minutes."` (its line 3066).
- Job 145183091846, a container job (`ubuntu:24.04`) with `container.volumes: /home/runner:/host-runner:ro`: the step timed out at 16:36:44.886Z, and at 16:36:45.23Z the next step, inside the container, found the same two lines under `/host-runner/actions-runner/cached/2.338.2/_diag/`.

So I build the guard on that record, as D12 says, and it writes `cut=true` only on the line for the first step's exact display name and its own `timeout-minutes`:

- It reads the runner's trace `_diag/Worker_*.log`, which the runner keeps until the job ends. A page file of `_diag/pages/` is uploaded and then deleted by the runner, so the guard does not depend on it.
- It finds the runner's directory from the running `Runner.Worker` process, not from a version written in the file.
- The `shard` and `alone` jobs of `dispatch-browser.yaml`, which run in the browser image, mount the runner's directory read-only (`/home/runner/actions-runner:/home/runner/actions-runner:ro`) instead of `/usr/bin/gh`: the guard calls no GitHub API, so it needs no `gh` and no `checks: read`. That replaces D9's mount and the two `checks: read` grants of W8a. I will tell INFRA-7837's architect which `container.volumes` lines this branch changes.
- If the guard finds no runner directory or no trace, it fails the job with a message that names what it could not read, and the second path does not run.

W10 item 7 then runs each case of `c-step-second-path` with this guard.
