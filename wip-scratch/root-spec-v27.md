## Summary

Legion's CI is slow because of waste, not because its runners are small. The merge queue merges about 3.8 pull requests an hour while more enter, so at the 90th percentile a pull request waits over 8 hours for a build slot. Seven of ten queue failures are not the removed entry's fault. The 360-job runner pool is full, mostly with pull-request work, so runner waits are most of a CI run's time. Quick wins land now as separate pull requests. Then one cache decides what runs, tests compute instead of waiting, and the pipeline becomes small.

## Problem

The review of 2026-12-04 measured cybermonklabs/legion over the 7 days to 2026-12-04T05:00Z, with the code at `main` 6fe28d84. Its summary, with a link to each part's method and data: dispatch://INFRA-6469/artifact/ci-review-2026-12-04-md. Each number below names its population where the population is not the whole week. Numbers marked as a model are estimates, not measurements.

**The baseline reading.** R1's script read the same window, 2026-11-27T05:00Z to 2026-12-04T05:00Z, with every merge-group run and seeded samples for the rest: dispatch://INFRA-6469/artifact/ci-reading-2026-12-04-md. It is the before reading that each check compares with. Over the 715 pull requests merged into `main`, last push to merge took 210.2 minutes at the median and 709.0 at the 90th percentile, first entry into the queue to merge 154.2 and 1,166.0, and first ready head to merge 312.7 and 1,989.6. Successful merge-group runs took 25.6 and 61.6 minutes. All workflows used 5,147.3 runner-minutes per merged pull request, each job rounded up to a whole minute. By the script's rules, without the review's 25 hand-read cases, 114 of the 152 removals for failed checks are not shown to be the entry's fault. Where a number below differs from the reading, the review read a sample or another window, and the checks use the reading.

**Where a pull request's time goes.** Over the 7 days to 2026-12-04T01:51Z, the time from a pull request's last push to its merge was 209 minutes at the median and 749 at the 90th percentile, over 735 merges (dispatch://INFRA-6366/artifact/legion-ci-change-to-merge-2026-12-04-md). Of the summed time, the wait for a build slot was 34%, earlier queue rounds and rebuilds 20%, green CI to the queue 29%, the pull request's own CI 8%, and the merge-group run that merged 8%. The wait for a build slot was 0.3 minutes at the median and 501 at the 90th percentile: most pull requests wait little, and the tail waits for hours.

**The queue merges less than enters it.** Since its build limit went from 10 to 5 on 2026-11-30, a full queue merged 3.81 pull requests an hour, in 77 saturated hours. Entries into the queue, re-entries included, came at 7.7 an hour over the week. A model of the queue with no removals gives 9.1 merges an hour at today's run times, so the queue works at about 40% of its rate (model). At 06:22Z on 2026-12-04 it held 76 entries, and one pull request had merged since 00:33Z.

**Most queue failures are not the entry's own.** Of the 152 removals for failed checks, the failing job's log was read for 151; one log is gone. 106 removals were not the fault of the removed entry: 67 removals for flaky tests, 26 for failures that hit several entries within 12 hours, 12 for infrastructure faults (hung or failed `apt-get update`, failed `ghcr.io` reads, GitHub 5xx answers, a lost runner, a hung `bun install`, the filter computation), and 1 for a job cancelled from outside its run. The removal whose log is gone later merged at the same head. Each removal cancels the groups behind it: by event timing, these removals cancelled 334 runs, about 95,500 runner-minutes a week (scaled from 292 job lists). A failing group took 26.5 minutes at the median and 78.4 at the 90th percentile to remove its entry (79 failures at build limit 5). The tmux and zsh install steps have no time limit of their own: on 2026-12-04 one hung `apt-get update` held a group for about 74 minutes, and its removal threw away 4 groups that had passed. Of 213 removals by hand, 58 were queue jumps, each of which rebuilds every group in flight.

**The runners are full, mostly with pull-request work.** Every job runs on standard GitHub-hosted runners, x64 and arm, under one limit of 360 jobs at once (GitHub Support raised it from 180 on 2026-11-18, dispatch://INFRA-1464/artifact/ci-capacity-md). Jobs used about 3.26 million runner-minutes in the week (estimate from sampled job lists): 324 jobs at once on average, and 4,527 runner-minutes per merged pull request. Pull-request events used 66.8%, merge groups 15.1%, and runs started by `workflow_dispatch` 12.5%. The median job wait is near zero below about 300 estimated jobs at once, about 6 minutes at 330 to 400, and 11 minutes above 400. In the week, 27% of runner-minutes went to slow suites on pull-request heads that a later push replaced, 7% to `workflow_dispatch` runs of `ci.yaml` on branches with no pull request, and 3.8% to CodeQL on replaced heads. A model of the pool gives a merge-group job wait half as long with 10% less demand, and near zero with 30% less.

**Runner waits are most of a run's time.** In samples of 80 green attempt-1 runs each, a merge-group run took 25.5 minutes at the median and 54.4 at the 90th percentile, and a pull-request run 33.4 and 74.2. Of the summed critical-path time, runner wait was 55% on merge-group runs and 63% on pull-request runs, and each job on the path waits again. In the 29 of 56 recent green merge groups that ran the browser suite, it ended last in all 29, through 5 jobs in series; the median such run took 62.1 minutes, 43.7 of them waiting. In those 56 groups, the `ci-ok` verdict waited 8.1 minutes at the median for a runner, to run for 6 seconds.

**CI tests again what did not change.** The Go test lanes reuse no test result: their Go test commands pass `-count=1` in 65 places in 17 workflow files, `ci-job-envoy-go.yaml` sets a `-exec` wrapper that turns off Go's test cache, and the Bazel plan of dispatch://INFRA-6699 turns off cached test results under `ci`. By the Go import graph of `packages/envoy` and `packages/daemon` (a static estimate), 236 of 714 merged changes reach no timed Go test, and the mean change reaches 23.7% of the Go test seconds that a merge group runs. In a sample of 385 pull-request runs, 59% ran a slow suite that the design keeps for the queue, and those suites used 50% of pull-request runner-minutes. At one read, 279 of 668 open pull requests carried a `lane:` label, and a label runs its suite again on each push that its paths select.

**Tests wait instead of computing.** Two sampled `envoy-go` legs kept their four CPUs 36% and 38% busy, while Postgres used 1.4 to 4.4 times the tests' own CPU: the tests wait on the real clock or on one database. The Go tests under `packages/` hold 851 `time.Sleep` calls in 413 files, although 357 files already use a fake clock (the repository's `internal/clock/clocktest` or Go's `testing/synctest`). In one race leg of the Dispatch API, the parallel phase of 1,228 tests takes 402 seconds, and each clone of a test database forces two checkpoints. One Go test added on 2026-12-02 takes 805 seconds for checks that take 0.4 seconds, and made its leg go from 3.3 to 15.5 minutes. A Go test has no time limit of its own: only each `go test` call and each job has one.

**The CI code is large.** `.github` holds 152,669 lines in 585 files: 18,660 lines of workflow YAML in 67 files (1.10 MB, against 102 KB at Tailscale and 33 KB at Angular), 107,082 lines of scripts and their tests, and at least 64 numbered rules that check the workflow text. Eight places decide which jobs run. A green merge-group run starts 54 jobs on average, and the 76 job definitions use 41 different setup sequences.

**Approved work does not land.** At one read on 2026-12-04, 139 open pull requests were approved but conflicted with `main` and were not in the queue. A long queue makes old bases, and old bases conflict: 54 of 63 open pull requests on a base 4 to 7 days old conflicted, against 10 of 173 on a base under a day old.

## Goals and non-goals

Goals:

- One reading of CI and the merge path, before and after each change (R1).
- Quick wins now, each its own pull request (R2 to R5).
- A short roadmap to the targets, each stage with its owner (R6 to R10).

Non-goals:

- Larger runners, a larger runner pool, or more threads in one test process, in place of a cut of waste. Independent work that runs in series today and can run in parallel jobs is in scope.
- A new retry that turns a red test green. A flaky test is fixed at its cause.
- Building Legion's steps between approval and the queue: dispatch://INFRA-6533 builds them. R10 holds the time from a pull request's first ready head to its merge, which includes them.
- The files where pull requests conflict most: dispatch://INFRA-6759.

## Requirements

:::requirement{#r-reading}
**R1. One reading of CI and the merge path, before and after each change.** The script dispatch://INFRA-6469/artifact/ci-reading-py reads one window of cybermonklabs/legion. It prints each time below as a median and a 90th percentile.

It prints the time from last push to merge, split into its parts. It prints the time from a pull request's first ready head (approved, with green required checks) to its merge, and from its first entry into the queue to its merge, with no reset at a removal. It prints the time from a push to the pull request's first `ci-ok` result, and from a merge-group run's creation to its first `ci-ok` result, for passing and for failing runs.

It prints the jobs in series on each run's critical path, built from the `needs:` of the run's own workflow files, and the share of the path that is runner wait, each suite's work path, and the jobs that each run starts. It prints the runner-minutes of every workflow per merged change, by event. It prints the queue's removals by reason, and the entries still in the queue at the window's end, with their age.

A push's time is the creation of the first pull-request run on its head. A pull request or run that it cannot read is printed as UNKNOWN with its number. Each change below has a reading before it and a reading of the 7 days after its merge, each a document on its issue that names its window. A change that does not depend on another change's effect does not wait for that change's reading. The baseline is dispatch://INFRA-6469/artifact/ci-reading-2026-12-04-md. From: dispatch://INFRA-6604/comment/5ddc743e-0984-4c53-8c3f-e472bfb40afd.
:::

:::requirement{#r-failures}
**R2. The queue removes an entry only for a fault of that entry.** Each cause of a removal that was not the entry's fault is found in the failing job's log and fixed at its cause, the cause with the most removals first: a flaky test, an infrastructure fault such as a hung package install or a failed image read, or a job cancelled from outside its run. A setup or install step that hangs fails within its own time limit, not the job's: the step that uses an action or runs a command has the limit. A job cancelled by anything other than its own run's failure or a newer run of the same group does not remove the group's entries: a run of the group's required work is created within 15 minutes of the cancel, and a required job that did not complete never counts as a pass. The two exceptions are a cancelled `pr-title`, a required check of its own that also checks an edited title, and a lost runner of the group's verdict job: each removes the entry, a role enters the same head again once, and the reading counts the removal. At the third such cancel of the same work in one group, the group fails and names the cause. A Legion role takes a queued entry out, or enters the same head again, only when its head must change or conflicts, when its design gate closed, when the architect ends a child whose pull request must not land, once per head when GitHub holds a clean entry unmergeable with no group, once per head when GitHub holds the entry unmergeable on a merge group whose failed required check was not the entry's fault, once per head after the queue removed the entry for a conflict with an entry ahead of it when the head no longer conflicts with `main`'s tip, once per removal when the queue removed the entry for a failed check that was not its fault (the runner of the group's verdict job lost, for example), or for the controller's move of a P0 to the front. Each such act is counted in R1's reading. This issue adds no retry that turns a red test green. In the 7 days after this work, at most 7 removals for failed checks are not the removed entry's fault, by the failing jobs' logs, classified as dispatch://INFRA-6469/artifact/ci-review-queue-md classifies them. From: dispatch://LINUX-1301/comment/db8968bd-e21e-4a41-b6e3-41319141ab01; dispatch://INFRA-6469/comment/443fd2bd-da12-467a-8941-a9fdaf9eb958.
:::

:::requirement{#r-hops}
**R3. At most three jobs in series on a run's critical path.** The three are the selector, the work and the verdict. On a merge-group run, the verdict waits for no new runner after the last required job ends. The browser suite's legs do not wait for its build jobs, its report merge is not on the path, and a scan of built files runs in the job that builds them. Each check that a removed job made stays, in another job. From: dispatch://INFRA-6469/comment/78d806d0-021f-4645-9510-5986c16abbea.
:::

:::requirement{#r-pr-runs}
**R4. CI runs only the work that a change needs.** A slow suite that the design keeps for the queue runs on a pull request only at a head where a check of that pull request's issue, or the trusted approval of a large pull request, needs its result, not again on each push. An agent that needs one job's result on a branch with no pull request runs that job, not all of `ci.yaml`. No agent merges `main` into a pull request's branch unless the branch conflicts or a check needs the newer base. CodeQL keeps Go's module cache and analyses only what changed where CodeQL can. Steps of one job that do not depend on each other run at the same time. In R1's reading of 7 days after this work, the runner-minutes of all workflows per merged change are at least 30% below the baseline reading's. From: dispatch://SAMI-1/comment/77c8d640-9810-49e2-8003-ab6196e6c865.
:::

:::requirement{#r-slow-tests}
**R5. The slowest tests are fixed at their cause: the first batch.** Each cut in the Design's list "The first batch of slow tests" lands, or its pull request shows by measurement that it saves nothing. After the batch, by R1's reading, each Go suite's work path in merge groups is at most 10 minutes at the median. A changed test still checks what it checked: no test is skipped or deleted to save time. From: dispatch://INFRA-6469/comment/6f97cae8-86d0-4603-809c-9e251f1722e4.
:::

:::requirement{#r-cache}
**R6. One cache decides what runs.** Pull-request runs, merge-group runs and runs on `main` run their tests under the build tool of dispatch://INFRA-6699, with one remote cache that all three share, and with test results cached. The build and test jobs only read the cache. An upload job writes first-attempt results, for runs of this repository's branches, pull requests included. The upload job runs no code of the change, and a pull request cannot change the upload job that runs for it. A result that failed for an input digest is never served as a pass for that digest. Each merge group requests every required target, and the cache decides which targets run. A change to any input of a target makes that target run again: before the cutover, one change of each kind of input (source, test data, a binary that a test builds, a lock file, a tool, a setting) is shown to run the targets that it reaches and no others. A daily run on `main` runs every target with no cache, and fails and names each target whose result differs from the cached one. Before the cutover, a replay of recorded runs gives the runner-minutes per merged change, cold and warm. After this stage, by R1's reading, a merge-group run and a pull-request run each take at most 10 minutes at the median and 20 at the 90th percentile. From: dispatch://LINUX-1301/comment/db8968bd-e21e-4a41-b6e3-41319141ab01; dispatch://INFRA-6366/ask/6ebf1018-8b1f-4d4f-80d0-ffc2fe0dc6a1#b-b4.
:::

:::requirement{#r-compute}
**R7. Tests compute instead of waiting.** Each test target declares its size, and the build tool fails a target that runs past its size's time limit. A test that waits for time to pass uses a fake clock where the code under test takes one. A test's database work is measured and cut at its cause: per-test clones, seeds and migrations. With no cache, each suite's work path, the browser suite's included, is at most 8 minutes. Shards are sized from recorded test times. One store holds each CI test result with its time, its head and its run, and a daily reading names each test that failed and passed with the same inputs. After this stage, by R1's reading, a merge-group run takes at most 10 minutes at the 90th percentile and a pull-request run at most 12. From: dispatch://INFRA-6469/comment/6f97cae8-86d0-4603-809c-9e251f1722e4.
:::

:::requirement{#r-small}
**R8. One small pipeline.** The machinery that R6 and R7 replace is deleted: the path-filter engine and its read tables, the lane labels, the hand-kept test legs, the verdict and queue workarounds whose reason is gone, the rules that check workflow text whose subject is gone, and their notes. The build graph is the one place that decides what runs. A run starts at most 10 jobs. The files under `.github/`, with every file outside it that a step of a pull-request or merge-group workflow runs, hold at most 5,000 lines together. Release code is not counted: each release workflow, each file that only release workflows run, and each file that a pull-request step runs only to test release code, with its tests. Nor are the product's own tests: a file that a test runner (`go test`, `bun test`, `playwright test`, `bazel test`) selects as a test is product code, not CI code, and only the scripts, actions and harnesses that a step runs by path or through a package script count. By this count, `main` at 6fe28d84 holds 200,588 lines in 685 files (dispatch://INFRA-7804/artifact/ci-reach-py). From: dispatch://INFRA-6469/comment/6f97cae8-86d0-4603-809c-9e251f1722e4.
:::

:::requirement{#r-queue}
**R9. The queue's settings follow the measurement.** After R2 to R6 land, the build limit and the group size are set from a replay of recorded weeks: a setting changes only on a replay reading, as dispatch://INFRA-6939 holds. A person who can change the ruleset makes the change. From: dispatch://INFRA-6939.
:::

:::requirement{#r-targets}
**R10. The targets.** By R1's reading of the 7 days after R2 to R9, a pull request's first entry into the queue to its merge takes at most 15 minutes at the median and 30 at the 90th percentile. Its first ready head to its merge takes at most 30 minutes at the median and 60 at the 90th percentile, with Legion's steps after the approval as dispatch://INFRA-6533 builds them. A failing merge group removes its entry within 20 minutes of the group's creation, at the 90th percentile.

The runner budget and the capacity replay of dispatch://INFRA-6469/artifact/spec@v3 pass, with every pass condition of its R1 and its R5 unchanged. In short: at most 300 runner-minutes of all workflows per merged pull request over a complete 14-day window, and, on a recorded week replayed at 1,348.571 ready pull requests a day within 360 simultaneous standard GitHub-hosted jobs shared with cybermonklabs/oh-my-pi, at least 99% of ready pull requests merge within 60 minutes each day, with a median merge-group run of at most 3.5 minutes. The window of these readings starts after the last change of R2 to R9 takes effect. From: dispatch://SAMI-1/ask/abd9b938-8033-4956-8c81-6b7d059f3230#b-b5; the correction of version 12, which keeps the budget and the capacity check in this issue's closing condition.
:::

## Verification

- One or more checks for each requirement, each with its negative control: dispatch://INFRA-6469/artifact/verification-md.

## Design

### Where the bottleneck is

The queue merges fewer pull requests than enter it, so the entries behind it wait. Its rate is set by three numbers: its 5 build slots, the time of one merge-group run, and the share of runs that merge. Today a green merge-group run takes 25 to 44 minutes at the median, by sample, and 875 of 1,918 runs passed. A model of the queue, fitted to the week, gives 9.1 merges an hour with no removals, against 3.81 measured: the queue works at about 40% of its rate.

The waits feed each other. Runners are one pool of 360 jobs, and the week averaged about 324 jobs at once, so a job waits about 6 minutes once the pool is near full. Two thirds of the runner time is pull-request work. Half of all runner time is runs on heads that a later push replaced, and slow suites that a `lane:` label runs on such heads take 27%. A long queue makes old bases, old bases conflict, and each conflict brings a push and a new pull-request run. The merge-group jobs then wait for runners, the groups take longer, and each failure that is not the entry's own cancels the groups behind it.

So larger runners are not the first fix: the jobs on the path wait for a runner, not for a CPU, and two sampled Go legs kept their CPUs 36 to 38% busy. A larger pool would hide the waste, not remove it. More build slots are not the first fix either: against the model's own 3.32 merges an hour for today, raising the build limit from 5 to 10 gives 1.14 times, because each removal then cancels more groups. The model gives 1.64 times with no removals that are not the entry's own, and 1.39 times with runs 10 minutes shorter. The pool model gives a merge-group job wait near zero with 30% less runner demand. The roadmap cuts each link, in this order: failed and cancelled groups (R2), jobs in series (R3), work that a change does not need (R4), slow tests (R5), work whose inputs did not change (R6), waiting inside tests (R7), the machinery that the earlier stages replace (R8), and last the number of build slots (R9).

### The roadmap

| Stage | Requirements | Who builds it | Target, by R1's reading |
| --- | --- | --- | --- |
| 1\. Quick wins | R2, R3, R4, R5 | dispatch://INFRA-7800 (R2), dispatch://INFRA-7796 (R3), dispatch://INFRA-7797 (R4) and dispatch://INFRA-7798 (R5), released at approval, in parallel | Each Go suite's work path ≤ 10 min at the median; ≤ 7 removals a week that are not the entry's fault; runner-minutes per merged change 30% lower |
| 2\. One cache decides what runs | R6 | dispatch://INFRA-6699 lands Bazel and its graph. dispatch://INFRA-7803 adds the remote cache, cached test results, few jobs and the daily run with no cache | Merge-group and pull-request runs ≤ 10 min median, ≤ 20 min p90 |
| 3\. Tests compute | R7 | dispatch://INFRA-7799 for every module and the browser suite, with dispatch://INFRA-1075 for `envoy-go` | Merge-group run ≤ 10 min p90, pull-request run ≤ 12 min p90 |
| 4\. One small pipeline | R8, R9, R10 | dispatch://INFRA-7804 for R8. This issue's own task reads R9's replay and R10's targets | First queue entry to merge ≤ 15 min median, ≤ 30 min p90; first ready head to merge ≤ 30 min median; ≤ 300 runner-minutes per merged change; v3's capacity replay passes |

The targets of stages 2 to 4 are estimates from this review's measurements, not results; each stage's child measures its own effect before and after its cutover.

Stages 1, 2 and 3 start at approval. Stage 2's child works on the Bazel setup of dispatch://INFRA-6699's pull request #6877, which is open, and its acceptance waits for that merge. Stage 4's child waits for the children of stages 2 and 3, because it deletes what both replace.

### Stage 1 in detail

**R2, removals.** With no removals that are not the entry's fault, the queue model gives 1.64 times today's merges an hour: the largest single gain measured. The causes, from the logs of 151 of the 152 removals for failed checks:

- 67 removals for flaky tests. The ten tests with the most removals caused 37: `TestListenerSIGTERMIsAnOrderedShutdown` (`packages/envoy/cmd/listener`) 9, `TestRepositoryCorrectionOpensAnOrdinaryRoundForEachIssueADefaultChangeMoved` (`packages/daemon/internal/daemon`) 5, a `crowded_test.go` test of `internal/dispatch/legion` 4, an enrol test of `internal/cipher/helper` 4, two `cireconcile` tests 3 each, an Inbox browser row 3, and three more with 2 each. Fixes of 15 of the 16 tests with the most removals merged on `main` between 2026-11-27 and 2026-12-03, mostly after their last removals in the window; the Inbox row's fix is open in #6768. What is left: three of those fixes that have no control, two causes that `main` still carries, 28 named tests that removed one entry each, and two unnamed visual failures.
- 26 removals for failures that hit several entries within 12 hours: a fault on `main` or a burst of load. The timing classifies them, not a cause read in the code.
- 12 removals for infrastructure faults: `apt-get update` in the install-tmux and install-zsh steps (3, one hung for about 74 minutes because the step has no time limit of its own), `ghcr.io` image reads (4), GitHub 5xx answers (2), a lost runner, a hung `bun install`, and the filter computation.
- 1 removal for a job cancelled from outside its run: #6861 on 2026-12-04 (run 47251097814). `ci-ok-report.sh` takes a `cancelled` job as the group's failure, and `ci.yaml` refuses a re-run of a merge-group run. The fix keeps the rule that a required job that did not complete cannot pass: the group's required work runs again instead.

Legion's own roles also take entries out. 57 removals came within a minute before a push to the queued branch: 51 of those heads conflicted with `main`, so a forward merge was needed, and 6 did not. 17 more were re-entries at the same head, each of which sends the entry to the back of the queue. For the package installs, cybermonklabs/legion#6900 of dispatch://LINUX-2412, which is open, pins zsh on arm64, uses the runner's tmux, bounds the steps and retries the image pull. The child adds what #6900 lacks, the amd64 pins of dispatch://INFRA-7429's patch, and so carries one fix, not two.

**R3, hops.** Three changes save 15.9 minutes of a merge-group run on average (p50 10.0, p90 38.2), by a re-timing of the 56 green merge groups created from 2026-12-03T08:25Z to 2026-12-04T05:00Z, 50 of them after #6578 merged. The two browser changes save 3.8 minutes of a pull-request run on average. These savings are modelled, not observed. The changes:

- on a merge group, the verdict gets its runner early and waits in place, so it needs no new runner after the last job ends: in those 56 groups `ci-ok` waited 8.1 minutes at the median to run for 6 seconds;
- the browser report merge leaves the path (each leg already fails on its own failed row, and the report's coverage reading moves to another job);
- the browser legs start with the other jobs, do their setup while the build runs, and then wait for the build's artifact instead of a new runner.

The `private-names` scan runs in the job that builds what it scans: today its own job takes one more runner in 66 to 88% of runs, and it lengthened the critical path in 6 of the 56 groups. A verdict that waits in place costs about 53,000 arm runner-minutes a week on merge groups, about 5 runners held (estimate), and R10's budget counts it. On pull requests it would cost about 431,000 runner-minutes a week, so a pull request keeps its verdict job and is held to three jobs in series: while the queue is full, a faster pull-request verdict only lengthens the wait in the queue. The one design on file for a verdict with no runner (dispatch://INFRA-6663/artifact/runnerless-ci-ok-design-md) was not built, among other reasons because it puts Dispatch on every merge.

**R4, work a change does not need.** The largest parts of the week's 3.26 million runner-minutes that the measurement shows no change needed (estimates from samples):

- slow suites that `lane:` labels run on pull-request heads that a later push replaced: about 885,000 (27%). `.github/ci-notes/ci.md` says that a label comes off once the run it asked for passes, unless a check of the issue names the suite. A suite then runs at the head where a check of the issue needs it.
- `workflow_dispatch` runs of all of `ci.yaml` on branches with no pull request: about 230,000 (7%). An agent that needs one job runs that job.
- merges of `main` into a pull request's branch: about 347,000 in all. Of 158 such merges in a sample of 150 merged pull requests, 74 named a conflict. A rule of the queue-jump terms asks for `main`'s tip within 2 hours. The agents' instructions change so that age alone starts no merge.
- CodeQL on heads that a later push replaced: about 123,000 (3.8%), 84% of pull-request CodeQL time, in a 16-minute job whose Go setup has its cache turned off (`codeql.yaml`).
- steps of one job that run in series though they do not depend on each other: `lint` takes 6.7 minutes at the median, and about 3 runner-minutes of every run can go (model).

These classes overlap. Before overlap, the four runner-minute estimates above sum to about 49%, above the 30% that the pool model needs for the merge-group job wait to fall near zero. Not every minute of them is waste: a run on a replaced head can still give an author useful feedback, and a merge of `main` whose message names no conflict may still have needed one. So R4's target is the measured 30%, not the sum. A 30% cut per merged change is not the same as 30% less demand when the merge rate also changes, so R1's reading measures both. The child chooses where the browser suite's pull-request lane (about 200,000 runner-minutes on replaced heads, with the references lane) and CodeQL run on a pull request, and states what an author loses in feedback. The `main` ruleset requires CodeQL's analysis of the head, so CodeQL still analyses each head that enters the queue.

**R5, the first batch of slow tests.** Each cut, from the measurement of 6 merge-group runs chosen across 2026-12-01 to 12-04:

1. `TestEachDeletionOfStaleFactsReadsItsListOnce` (`legionfacts`), added on 2026-12-02, takes 805 s for checks that take 0.4 s. Postgres spends the time, on an 80,000-row seed and three deletions; the split between them is not measured. The test made `envoy-go` leg 5 go from 3.3 to 15.5 minutes. dispatch://INFRA-6315 found it; no pull request fixes it.
2. `envoy-go-race` leg 6 runs three forced-order test steps and one script test (171 s in all) after its tests; they move to a shorter leg.
3. `internal/dispatch/legion` runs 126 of 131 tests one after another, 640 s at about 3% of a core; each test has its own rig. Open #6041 of dispatch://INFRA-6318 makes them parallel.
4. Rows that are serial only to measure memory or CPU under the race detector move to the plain lane: `spec_form_bound_test.go` (151 s), `upload_rebuild_test.go` and `document_copy_test.go` (147 s and 87 s). Open #6034 and #6033 of dispatch://INFRA-6351 and dispatch://INFRA-6350 change two of those files but keep their rows in the race lanes.
5. `dispatch/store`'s two race groups (471 and 632 s) are balanced. Queued #6009 of dispatch://INFRA-6349 cuts them to 143 and 254 s in its own runs.
6. The open pull requests that dispatch://INFRA-6669 left: #6583 (`admit`: its 529 observed tests ran serially, 352 s), #6602 (the pi-legion kept-notice row, 358 s) and #6651; and #6487 of dispatch://INFRA-6794 (`natscallout`, 198 → 103 s in its plain lane).
7. `TestTheMentionSenderClaimModel` takes its logger as an argument, so its search can run in parallel (247 s); `infra/gcp`'s rows, which own their servers, run in parallel (285 s); the CI-store memory step gets its own job (94 s).
8. Where these cuts leave a race lane above 10 minutes, its test groups are dealt again from measured times: `envoy-go-race-api` and `daemon-go-race`.

A cut that another tree's open pull request already carries counts here when that pull request merges; the R5 child does not write it again, and takes it back if the pull request closes unmerged. dispatch://INFRA-1075's tree continues `envoy-go`'s other cuts.

### Stage 2: the cache decides what runs

Bazel's graph alone does not cut the merge group's work: dispatch://INFRA-6699's own replay of its plan, which turns cached test results off, puts merge-group runner-minutes 1.7 to 3.5% higher. A merge group tests the summed change of every entry ahead of it, so selection alone reaches many targets. A cache keyed by each target's inputs removes that cost: a target that a pull-request run or an earlier group already tested with the same inputs does not run again. By the Go import graph, a third of merged changes reach no timed Go test.

The child of this stage adds to dispatch://INFRA-6699's setup: a remote cache that pull-request, merge-group and `main` runs share, cached test results (Bazel's default, which dispatch://INFRA-6699's D12 turns off under `ci` and names this issue to add), a merge group that requests every target, the daily run with no cache, Bazel's own toolchains in place of the per-job setup, and few jobs: test shards, lint, the browser suite and the verdict. The write path is the owner's decision (dispatch://INFRA-6366/ask/6ebf1018-8b1f-4d4f-80d0-ffc2fe0dc6a1#b-b4): runs of this repository's branches, pull requests included, publish through an upload job, and the jobs that run the change's code only read. dispatch://INFRA-6366's design names `bazel-remote` over a bucket as the service; the child builds that unless its measurement shows a reason to change, which goes to the owner.

A stale cache hit is the risk of this stage, so R6 proves correctness before speed. dispatch://INFRA-6699's own probe found two undeclared inputs once Bun's files were copied into a sandbox, and its plan runs some targets with no sandbox. Before the cutover, the child changes one input of each kind and shows that the targets which read it run again. The daily run with no cache then catches what that proof missed, and names the target.

The cost target is far from today: 300 runner-minutes per merged pull request is 93% below this review's 4,527. So R6's replay of recorded runs, cold and warm, gives the stage's cost before its cutover, and R1's reading after it.

### Stage 3: tests compute

The Go tests under `packages/` hold 851 `time.Sleep` calls in 413 files; 357 files already use a fake clock, the repository's `internal/clock/clocktest` or Go's `testing/synctest`. Go runs a package's serial tests before its parallel ones, so serial tests sit on the leg's path. Low CPU on the runner does not always mean a clock wait: Postgres is one server per job, and it can be the serial resource. `storetest` already clones each test's database from a migrated template, but each clone forces two checkpoints, and the API's parallel phase of 1,228 tests takes 402 seconds in one leg. The child measures each module's database cost (clones, seeds, migrations) and cuts it at its cause.

The browser suite is the longest suite when it runs: its work path is 16.1 minutes at the median, in six balanced shards of about 12.6 minutes, over 14,435 row-seconds per run. 56% of those row-seconds are in rows under 10 seconds, so the cut is per-row setup, such as a corpus that each row seeds again, not one slow row. The child carries this with dispatch://INFRA-1109, which holds the browser suite's own design.

Bazel's test sizes give each target a time limit that fails a slow target by name, which today nothing does for a Go test: the 805-second test landed with a comment in `.github/go-legs.yaml` that says 70 seconds. The results store takes Bazel's build events, which also give the recorded times for the shards.

### Stage 4: one small pipeline

`.github` holds 152,669 lines. A large part of it does by hand what a build tool does: 24,896 lines compute path filters from a hand-kept read table, 7,969 lines keep test legs by hand, 7,906 lines work around the queue's verdict, and at least 64 numbered rules check the workflow text. With the graph and the cache in place, these go, and R8's line count holds the result. For comparison, Angular's workflows hold 33 KB and Tailscale's 102 KB, against 1.10 MB here.

### Standard practice

- Google's rule of thumb is to run fast, reliable tests before submit, and slower ones after (Software Engineering at Google, chapter 23, https://abseil.io/resources/swe-book/html/ch23.html).
- A build tool keys each result by its inputs and shares it between runs (https://bazel.build/remote/caching). Angular runs `bazel test` with a remote cache and caches test results (https://github.com/angular/angular/blob/main/.github/workflows/ci.yml). On Linux, Tailscale runs `go test` without `-count=1`, so Go's cache replays unchanged packages (https://github.com/tailscale/tailscale/blob/main/.github/workflows/test.yml).
- GitHub's merge queue removes an entry whose group fails and rebuilds the groups behind it, and its build concurrency limits how many groups run at once (https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue). So a failure that is not the entry's own costs every entry behind it.
- Go's `testing/synctest` runs time-based tests on a fake clock (https://go.dev/blog/testing-time). Bazel's test sizes give each test target a timeout (https://bazel.build/reference/test-encyclopedia).

### Other trees

- dispatch://INFRA-6699 (Bazel, in dispatch://INFRA-4858's tree): stage 2 builds on it. Its D12 names this issue as the one that adds the remote cache.
- dispatch://INFRA-1075 (`envoy-go`): its approved R5 requires `-count=1` in the plain and race lanes. R6 replaces it with cached results for the tests that move under the cache. Approval of this spec approves that change for those tests, and this tree's architect tells that tree's.
- dispatch://INFRA-3411 and dispatch://INFRA-5794: the open #5852 adds a once-retry of a failed Go test in a merge group, by their approved decision. This issue adds no retry and does not change theirs. dispatch://INFRA-7107 takes the Playwright retry out of CI.
- dispatch://INFRA-6533 builds Legion's steps between approval and the queue: retro after the merge, the tester and the reviewer on one head, and a sign-off that starts the merge. Over all 713 pull requests that qualified, green CI to the first entry took 25% of the time from last push to merge and 21 minutes at the median; for Legion's own issue pull requests it took 56 minutes at the median. While the queue is full, a faster step there mostly lengthens the wait in the queue. R10's ready-to-merge target holds that tree's outcome, and this tree's acceptance waits for it.
- dispatch://INFRA-6939 holds the queue's settings, which change only on a replay reading. Its replay tool is agent-infra's `scripts/mqreplay.py`.
- dispatch://INFRA-6534's merge window keeps a pull request out of the queue while it would conflict with ready work of higher rank. Of 148 removals for a conflict that the review could read, 132 conflicted with the merged change of an entry that was already in the queue, by timing, when the removed pull request entered it; for the 121 of them that it could time, GitHub found the conflict a median of 441 minutes later. This finding went to that tree's architect.
- dispatch://INFRA-6759 splits the files where pull requests conflict most.
- dispatch://LINUX-2412 measures the same time for the pull requests of its own tree, and its open #6900 fixes setup stalls that R2 also counts.

### Statements of The Spec

The Legion document's component `legion-change-integration` covers how Legion follows a pull request, not what CI runs. The infrastructure document's component `build-and-release` holds what CI runs: `lint-builds-legion-each-release-target`, `envoy-go-checks-runs-each-gate-group`, `e2e-workflow-runs-oh-my-pi-proofs-hosted`, `daemon-api-contract-files-agree`, `two-builds-first-rollout-tag-pinned` and `two-builds-first-rollout-build-guarded`. The work keeps each of these true. Where R6 or R8 moves or removes a job that a statement names, that child's production check gives the statement's new text and its test. The new statements that this tree's merges make true go under `build-and-release`.

## Decisions

- **The queue's rate is the bottleneck, so waste is cut before build slots or runners are added.** Against the queue model's own 3.32 merges an hour for today, raising the build limit from 5 to 10 gives 1.14 times while builds per merge rise from 4.1 to 7.6, because each removal then cancels more groups. No removals that are not the entry's own give 1.64 times, and runs 10 minutes shorter give 1.39 times. So R9 comes after R2 to R6. A larger runner or a larger pool was weighed and left out as a first fix: the jobs on the path wait for a runner, not for a CPU.

- **The merge group stays `ALLGREEN`, and its group size stays 4 until R9's replay.** `HEADGREEN` would let a later group vouch for an entry ahead of it, but each group's jobs are selected from its own parent's change, so a later group that passes does not test the entry ahead. In the queue model, a group size of 1, 8 or 20 changes nothing, because GitHub does not combine builds. R9's replay can change either setting.

- **Test results are reused through the build tool's cache, and runs of this repository's branches write it through an upload job.** This follows the owner's decision on dispatch://INFRA-6366/ask/6ebf1018-8b1f-4d4f-80d0-ffc2fe0dc6a1 and dispatch://LINUX-1301/comment/db8968bd-e21e-4a41-b6e3-41319141ab01. A target with an undeclared input can give a stale pass, so R6 proves each kind of input before the cutover and keeps the daily run with no cache after it. For the tests that move under the cache, this replaces dispatch://INFRA-1075's R5 (`-count=1`) and dispatch://INFRA-6699's D12 (`--nocache_test_results` under `ci`); D12 already names this issue as the one that adds the remote cache. Each of those trees' architects is told.

- **No Go test cache before Bazel.** Go's own test cache through a shared store would come sooner, but the store would be built twice, and Go's cache does not see what a test's child processes read: many of these tests build and start binaries. dispatch://INFRA-6669's trial of Go's cache through `actions/cache` added 0.35 minutes per replayed pull request. Stage 1 carries the gains until stage 2.

- **No new retry, and no quarantine.** A flaky test is fixed at its cause and stays a blocking test meanwhile. This issue does not change the once-retry of a failed Go test in a merge group that dispatch://INFRA-5794 adds under dispatch://INFRA-3411's decision.

- **Queue jumps stay as the controller runs them.** In the queue model the week's 58 jumps cost the merge rate a factor of 1.22, and they cost about 53,800 runner-minutes, because a jump rebuilds every group in flight. They serve a P0 that must not wait behind other work (dispatch://SAMI-1/comment/9db94820-fdf7-4366-85b3-910048593e02). Once stage 1 makes the queue short, a jump buys little. R1's reading counts them.

- **Four children left this tree, and two fold into this tree's new children.** dispatch://INFRA-6455, dispatch://INFRA-6739, dispatch://INFRA-6753 and dispatch://INFRA-6456 are CI security, not CI speed. They are roots of their own now, at their own priority, for the controller to admit. dispatch://INFRA-6669's open work (#6583, #6602, #6651) goes to dispatch://INFRA-7798. dispatch://INFRA-6663's question, the runner wait of short required checks, goes to dispatch://INFRA-7796: arm64 and x86_64 runners now wait alike, so its move of CodeQL to another runner label no longer helps.


Content: sha256:f45ff2a511e232485d172aff8608b4ef7c91c12bd955149681a7b7cbd2f52ba1
Approval: awaiting, waiting on human (requested by 01a23f8a-62a0-743f-8057-ce1eaf5eee86, ask 3885504e-0914-4d10-8de8-f9a141bd71b7)
