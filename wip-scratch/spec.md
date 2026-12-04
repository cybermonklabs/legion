## Summary

In 7 days, setup faults removed 11 entries from cybermonklabs/legion's merge queue: hung or failed apt index reads, failed image reads and downloads, 502 answers to a GitHub read, a stalled Bun install and a filters fault. zsh and tmux installs read no apt index. Pulls, downloads and GitHub reads try again after a fault of the network and stop at once on a permanent answer. Every frozen `bun install` runs in bounded attempts, and each install or download step of every workflow has a time limit of its own, below its job's.

## Problem

Measured on cybermonklabs/legion over the 7 days from 2026-11-27T05:00Z to 2026-12-04T05:00Z, at `main` 6fe28d84, by the root's reading (dispatch://INFRA-6469/artifact/ci-reading-2026-12-04-md) and the queue review (dispatch://INFRA-6469/artifact/ci-review-queue-md).

**A hung setup step holds the front of the queue.** A failing group takes 26.5 minutes at the median and 78.4 at the 90th percentile from its run's creation to the removal (79 removals at build limit 5). By a text match of the workflow files at `main`, 1 of the 8 apt steps has a time limit of its own, 0 of the 16 image-pull steps, and 1 of the 44 `bun install` steps. Twice, `apt-get update` in "Install tmux" hung until the job's 75-minute limit. On 2026-12-04 one such hang (#6307, run 47255381305) threw away 4 groups that had passed.

**Setup faults removed 11 entries.** By the queue review's hand reads, 12 removals were setup faults: 2 hangs of `apt-get update` in "Install tmux", 1 failed `apt-get update` in "Install zsh", 4 failed `ghcr.io` manifest reads, 1 run of 500 answers to the `install-omp` download, 1 run of 502 answers to a GitHub read, 1 stalled `bun install` and 1 filters fault, which make 11, and 1 lost runner, which dispatch://INFRA-7845 fixes. A removal cancels the groups behind it, so a fault at the front of the queue throws away their runs too.

## Goals and non-goals

Goals:

- A setup step that hangs fails within minutes, at its own limit.
- A fetch outlasts a short fault of the network, and stops at once on an answer that a retry cannot change.
- Every fix is at its cause and has a control.

Non-goals:

- A retry of a failed test, or of a job that failed. A retry here fetches a file again.
- A job whose runner was lost: dispatch://INFRA-7845 runs its work again.
- The merge of the browser reports, which dispatch://INFRA-7796 takes off the verdict's path.
- Shorter runs: the other children of dispatch://INFRA-6469 own them.

## Requirements

:::requirement{#r-setup}
**R1. A setup step fails only for a fault that persists.** The steps that install zsh or tmux read no apt index. In every workflow under `.github/workflows`, an image pull, a download, and a GitHub read through `.github/scripts/gh-read.sh`'s `gh_read` try again after a fault of the network: a dropped connection, a timeout or a 5xx answer. They try again only within the step's own time limit. On an answer that a retry cannot change (not found, denied, unauthorized, or a digest that does not match), they make no further request: a permanent 404 is one request. Each class of the Design's table "Setup faults" that this issue or cybermonklabs/legion#6900 carries has its fix on `main` once this issue merges, and this issue merges only after #6900. Each class that the table gives to dispatch://INFRA-7845 or dispatch://INFRA-7796 is that tree's to fix and to prove, and dispatch://INFRA-7800's R2 reads every class. No step runs a test again. From: dispatch://INFRA-7800/spec#b-r-setup
:::

:::requirement{#r-step-limit}
**R2. Each install or download step fails within its own time limit, below its job's.** This applies to each step of each workflow under `.github/workflows` that installs a package or a tool, pulls an image, restores a cache, checks out the tree or downloads a file, directly or through a composite action under `.github/actions`. Each such step has a limit of its own: its `timeout-minutes`, or a time limit on its command. The limit is 1.5 times that step's own longest successful run in its workflow's runs of the 7 days before the change, rounded up to a whole minute, and at least 2 minutes. It is at least 1 minute below its job's `timeout-minutes` (360 where the job sets none). A step that bounds each of its own attempts, as the zsh and Bun installs of #6900 do, has a limit sized from those bounds that covers all its attempts. A hang of such a step fails its job within that limit, not at the job's limit. A step that continues on error and that a second path for the same fetch follows, such as a second checkout or a second read of the same artifact, ends at its own limit, and the second path has a limit of its own. A second path to the same source runs only after its limit cut the first step, and a second source may run after any failure of the first. The job fails when the second path fails, so a hang never runs to its job's limit. From: dispatch://INFRA-7800/spec#b-r-step-limit
:::

## Verification

- One check for each requirement, each with its negative control: this issue's verification.md.

## Design

The checks are proven on the pull request's own CI runs of cybermonklabs/legion, on the scripts' and actions' own tests with stand-in servers, and on the merge-group runs after the merge. CI work follows `skill://developing-ci`.

### Setup faults

| Class | Removals | Example run / job | Fix | Who carries it |
| --- | ---: | --- | --- | --- |
| `apt-get update` hung in "Install tmux" until the job's 75-minute limit | 2 | #6307 47255381305 / 144788370169, and #6720 47004148876 / 143906756850 | The runner image has tmux, so the step reads no apt index. Where tmux is missing, it installs pinned packages, not `apt-get update` | #6900 (dispatch://LINUX-2412) adds the `install-tmux` action, which uses the runner's tmux. This issue replaces its `apt-get` fallback with the tmux pins of dispatch://INFRA-7429's patch |
| `apt-get update` exited 100 in "Install zsh" (mirror sync) | 1 | #6610 46823512123 / 143264435168 | zsh comes from Ubuntu 24.04's `noble` release pool, pinned by sha256, with no index read | #6900 adds the `install-zsh` action with the arm64 pins, for `claude-envoy` and `dispatch-ui`. This issue adds the amd64 pins of dispatch://INFRA-7429's patch, for `dispatch-unit-repeat.yaml` |
| The ghcr.io manifest read failed in "Pull … test container images" | 4 | #6366 46385020554 / 141735185798, and 3 more in dispatch://INFRA-6469/artifact/ci-review-queue-md | `pull-test-images` tries a failed `docker pull` once more, except for a permanent answer | #6900 |
| GitHub answered 500 to the install-omp release download, 4 times in 7.4 s | 1 | #6444 46741677007 / 142980760594 | `install-omp` tries again on a 5xx, a timeout or a dropped connection for up to 2 minutes, and stops at once on a 4xx. Today `curl --retry 3 --retry-all-errors` also tries a 404 four times. It still checks the digest | This issue. dispatch://INFRA-1545 owns the download retries of the other tools and is told |
| GitHub answered 502 three times, in about 65 s, to dispatch-browser/merge's read of the run's jobs | 1 | #6861 47226746681 / 144715964085 | The report merge leaves the verdict's path, since each browser leg fails on its own failed row. `gh_read` outlasts a short 5xx outage (below) | dispatch://INFRA-7796 moves the report merge. This issue changes `gh_read`. #6900 counts this class first |
| The runner received a shutdown signal | 1 | #6057 46755306161 / 143030674554 | A replacement run of the lost job's work | dispatch://INFRA-7845 |
| `bun install --frozen-lockfile` hung until claude-envoy's 10-minute limit | 1 | #6279 46878284838 / 143455456070 | Each attempt of the install has a bound, and a cut attempt is tried again with the package cache that it filled | #6900 for claude-envoy. This issue uses the same wrapper in every other `bun install --frozen-lockfile`, in a workflow step or in a script that a step runs, such as `ci-filters-generate.sh`. A `bun install --lockfile-only`, which checks the lockfile and installs nothing, stays as it is |
| `ci-filters-generate.sh` could not compute the filters, so lint refused | 1 | #6847 47083137095 / 144174394683, and its `changes` job 144172037457 | In `changes`, `bun install --frozen-lockfile` hung and was cut at its 3-minute step limit, which continues on error. So `bunx --no-install tsgo` found no binary, the generator wrote the fail-open filters file, `changes` concluded `success`, and lint refused the file. The fix is the bounded-attempt install in `changes`, so a stalled attempt is tried again with the package cache that it filled. Lint still refuses a fail-open filters file | This issue |

One more removal that the queue review read as a flaky job that hung is setup time: #6441's `dispatch-browser / visual` job spent 12 of its 15 minutes in `bun install`, which the bounded install serves.

A retry here fetches a file again. It never runs a test again, and every permanent answer still fails the step at once.

**GitHub reads.** `gh_read` (`.github/scripts/gh-read.sh`) makes three attempts, 10 and 20 seconds apart, on any failure but status 75 with a known deadline, which it returns at once, and `gh-read.test.sh` holds that: its case "gh_read still climbs its ladder on any other refusal" expects three requests on a permanent 404. Three 502 answers in about 65 seconds removed #6861's first group. So `gh_read` changes in two ways. On a 5xx, a timeout or a dropped connection it tries again with growing waits for up to 2 minutes, within the step's limit. On a 4xx that is no rate limit it makes no further request. It reads the status from the answer, or, for a read that `gh` makes in pages, from `gh`'s `(HTTP <code>)` text. A caller that reads a resource GitHub may not show yet (a run that has just started) waits for it in its own code. `gh_read` also carries writes (`post-check-run.sh`, `ci-ok-reconcile.sh`) and `git ls-remote` (`cancel-started-act.sh`). A write stops at once on a 4xx that is no rate limit, as a read does, and keeps today's three attempts on a 5xx, a timeout or a dropped connection, since a write that GitHub received can land twice. `git ls-remote` is a read. A step that reaches `gh-read.sh` sets `STEP_TIMEOUT_MINUTES` equal to its own limit (`check-workflow-files.sh`, `check_timeout_variables`).

**Every fetch path.** R1's rule holds for each distinct way a workflow fetches: the `install-omp` action, `pull-test-images`, the shared tool fetch `ci_tools_curl` of `.github/scripts/ci-tools.sh`, which runs `curl --retry-all-errors` and so repeats a 404 today, the signing-key download of `ci-job-daemon-go.yaml`, which uses the same flag, each direct `docker pull` that remains after #6900, and `gh_read`. A fetch through a GitHub action, such as `actions/checkout`, `actions/cache/restore` or `actions/download-artifact`, is listed with the retry that the action makes itself, and gets its step limit here. The pull request lists each fetch path with the workflows that reach it. `pull-test-images` reads a digest that does not match as a permanent answer.

Many `bun install` steps that succeeded were slow. Of 10,265 successful runs, 36 took more than 2 minutes, 14 took between 361 and 401 s, and 12 of those took 361 or 362 s. A cluster at one duration points to a fixed timeout that ends a stalled fetch. Its cause is not read yet. So the bounded attempt is the fix of that class, not a longer step limit.

### Step limits

Each step takes its own limit: 1.5 times its own longest successful run in its workflow's runs of the 7 days before the change, rounded up to a whole minute, at least 2 minutes, and at least 1 minute below its job's `timeout-minutes`. A step's own runs, not its kind's, set the limit. `typecheck`'s cache restore took 21 s at the longest in 286 runs, so its limit is 2 minutes in its 10-minute job. The longest cache restore of any job, 405 s in `step-models-chain`, would give 11 minutes, which is past `typecheck`'s own limit. Where 1.5 times a step's longest run does not fit below its job's limit, the step's limit is its job's limit less 1 minute, and the pull request body names the step. A step with no successful run in the 7 days takes the longest run of its workflow's last 30 days. A step with none in 30 days takes 1.5 times the longest successful run of its kind in the table below, rounded up, at least 2 minutes, and a step of a kind that the table does not hold takes 1.5 times the longest successful run of the same action or command in any workflow of those 30 days, or 5 minutes where there is none. The pull request body names each such step. A matrix job's step takes the longest run over its legs, and a step is matched across runs by its `uses` or its `run` text, not only by its name. The factor 1.5 cuts no successful run of the window. A limit of 3 times the 99th percentile of each kind would have cut 36 successful `bun install` runs and 3 successful pulls and cache restores. The 2-minute floor covers a runner that is slow to start a step.

The scan covers every workflow under `.github/workflows`, as the root's check does, not only those that `ci.yaml` reaches: a release or nightly step that hangs holds a runner as long. A step that uses a composite action takes its limit on the step that uses the action, or on its command.

The longest runs by step kind, from the merge-group jobs of the window (45,846 jobs of the 167 failed runs, of the 63 cancelled runs behind a removal, and of 292 runs of a sample of 300 cancelled runs), for scale:

| Step kind | Successful runs | 99th percentile (s) | Longest in any job (s) |
| --- | ---: | ---: | ---: |
| "Install tmux" | 2,796 | 15 | 38 |
| "Install zsh" | 303 | 27 | 34 |
| "Pull … image(s)" | 7,943 | 38 | 214 |
| `actions/cache/restore` | 17,908 | 79 | 405 |
| `actions/checkout` | 27,261 | 25 | 58 |
| `actions/setup-go` | 18,766 | 13 | 111 |
| `setup-bun` | 10,501 | 6 | 112 |
| `install-omp` | 3,889 | 5 | 31 |
| The other `install-*` actions | 16,670 | 4 | 65 |
| `bun install --frozen-lockfile` | 10,265 | 23 | 870 |

The pull request computes each step's value again from its workflow's runs, and the step's comment names the reading.

A step that continues on error, as the install of the `changes` job does, still ends at its own limit. Where no second path follows it, its job fails within that limit, as R2 says: in `changes`, an install whose last bounded attempt failed fails the job, in place of the fail-open filters file that lint refuses. Three workflows follow such a step with a second path, which R2 keeps: the second checkout of `ci-job-dispatch-two-builds.yaml`, each second read of an artifact in `dispatch-browser.yaml` through `dispatch-browser-fetch-artifact.sh`, and the second sources of `ci-job-tool-fallback.yaml`, whose job proves that a faulted first source falls to the second. At #6900's head c49a397a, the second checkout and each second read run after any failure of their first step (`if: steps.<id>.outcome != 'success'`), so after a permanent answer they send a further request. They change to run only after a first step that its limit cut, which is the case their step names give ("after a first attempt that did not complete"). A step that fetches in bounded attempts has a limit that covers all its attempts and their waits.

`check-workflow-files.sh` holds each workflow file below 64,000 bytes (`LIMIT`), and `release.yaml` holds 63,514. Where a step's limit does not fit in its file, the pull request first moves text of that file into a script or a composite action. It does not change that limit.

### Work on top of #6900

cybermonklabs/legion#6900 (dispatch://LINUX-2412) is open. It carries the `install-tmux` and `install-zsh` actions, which replace five zsh and tmux steps, the image-pull retry of `pull-test-images` and the bounded Bun install of `claude-envoy` (`.github/scripts/install-frozen-bun.sh`). This issue changes nothing in #6900's own pull request. Work that depends on unmerged work starts now, stacked on its branch (dispatch://INFRA-1720/ask/638d96e1-2001-4de2-9e4d-c34ea515b07f), so this issue's branch starts from #6900's branch and builds on its lines: the amd64 pins, the tmux fallback, the zsh and tmux step of `dispatch-unit-repeat.yaml`, which #6900 does not change, the wrapper in every other `bun install` and the limits of those steps. Its pull request merges only after #6900 has merged, with `main` as its base, since the check on zsh and tmux reads the first merge-group run after #6900's merge. Where #6900 changes in review, this branch takes the change.

### Other trees

- dispatch://INFRA-7429 holds the pinned zsh and tmux patch for arm64 and amd64, with no pull request. This issue lands the part that #6900 does not carry, so dispatch://INFRA-7429 can close into this issue.
- dispatch://INFRA-1310 and dispatch://INFRA-1545 own the retries of the other tool downloads. Their pull request #2918 is open with changes requested, and it changes `install-omp` too. This issue carries each fetch path of R1 that `main` does not fix when its pull request goes to review, and tells dispatch://INFRA-1545's architect, in a `dispatch comment` on that issue, which lines it changed. Of the two pull requests, the one that merges second merges `main` forward and keeps both changes.
- dispatch://INFRA-1593 (backlog) names envoy-smoke's image pull, which `pull-test-images` serves.
- dispatch://INFRA-7796 moves the merge of the browser reports off the verdict's path. This issue changes `gh_read`, which that read and others use.
- The child of dispatch://INFRA-6469 that makes the pipeline small deletes the path-filter engine later. The filters fault is fixed now, since it removes entries now.

## Decisions

- **A fetch is tried again, and a test is not.** A dropped connection or a 5xx answer is a fault of the network or of GitHub, not a result of the change. A test that failed is a result. So downloads, pulls and reads retry within their step's limit, and fail at once on a permanent answer. No test, and no job that failed, runs again. This is the rule of dispatch://LINUX-2412/comment/576fc9f9-0029-4992-8dc7-ca951fc1d4bc and of `skill://developing-ci` ("Re-run only the failed jobs after an infrastructure failure").
- **Each step's limit comes from its own runs and stays below its job's limit.** A limit per step kind gives `typecheck`'s cache restore 11 minutes in a 10-minute job. A fixed 3 or 5 minutes cuts the 405 s cache restore of `step-models-chain` and the 6-minute `bun install` runs that succeeded. A limit from the 99th percentile of each kind cuts 39 successful runs of the window. The bounded `bun install` attempt removes the 6-minute stall itself.
- **The pins of dispatch://INFRA-7429 land through this issue, on top of #6900.** Both change the zsh and tmux steps. #6900 replaces five of them, and already installs zsh from pinned arm64 packages and uses the runner's tmux, but keeps an `apt-get update` fallback for tmux and refuses zsh on amd64. Adding the rest of dispatch://INFRA-7429's pins after #6900 merges gives one change to each line.


Document token: sha256:0cd7da983aa2037620feb5aa4be265003f0d08d7d902dea4aa0a5049a46d48f4
