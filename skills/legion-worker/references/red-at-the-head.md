# A red check at the head of the pull request

Read it when you hold `implementing`, in a fix or in your own step, and a check is red at the head of the issue's pull request: your role prompt says how each such failure reaches you.
Retro re-runs nothing.

A red the change did not make costs the task a lap: a commit, a new CI pass and each later step again.
So such a red gets no commit: write it down, then run its failed jobs once more, at most once for each head.

## Which red is the change's

1. A check that judges the pull request itself, such as the title check, is the change's when its output names the pull request's own field (its title, body, labels, branch name or commits) as the cause.
   Where its output names a comment or a review, tell the architect: nobody re-runs it.
   A fetch, a limit or a runner that failed in that check is read by the fourth reading.

2. An aggregate check is resolved to the lane that failed it, which is judged in its place.

3. A failing test is the change's when its own package is one the pull request changes: the Go package for a Go test, the directory of the test file for a Bun or a Playwright suite.
   A pass in your own pod does not move it.

4. A failure in no test is the change's only when the failing step reads a file the pull request changes: the workflow file the job runs, the manifest or the lock file the step installs from, or the Dockerfile it builds.

A lint, type, build or format failure of the change's own code is the change's.
These are not the change's: a fetch that answered 5xx, a name that did not resolve, a registry, a cache or a package index that refused the step, a runner that ended, a job GitHub cancelled, and a job its own time limit killed.

## What each red gets

- A red the change made gets no re-run: fix its cause, the code with a commit or the pull request's own field with an edit.
  In a fix, commit in the fix's working copy and push as your role prompt's fix paragraph says.

- A red outside the change gets the record, the one re-run and no commit.
  Once the re-run settles, a fix that holds no other failure ends with no commit of yours, as your role prompt's fix paragraph says: the full `implement` record carries `redAtTheHead` again, and its `head` is the head the fix started at unless the end push took a commit of a step beside you.
  In your own step, go on with the step.

## The record comes first

Before the `gh run rerun` call, write an `implement` handoff record with `dispatch handoff-write --issue <issue> --phase implement --body-file -`.
Its body carries `redAtTheHead`, a list with one entry per red, and each entry names all eight of these:

1. the repository

2. the pull request

3. the head commit

4. the check

5. the run id

6. the attempt

7. the failed job

8. the failing test or step, with the first line that states the failure

For example: `{"redAtTheHead":[{"repository":"<owner>/<repo>","pullRequest":<n>,"head":"<sha>","check":"<check>","runId":<run-id>,"attempt":<a>,"failedJob":"<job>","failure":"<test or step>: <first line>"}]}`.

Read that first line with `gh run view <run-id> --log-failed`.
A read that fails is recorded as failed, with its error, and the re-run goes ahead.
A log with no line that states the failure is recorded so, with the step and what the log did hold.
This record is a version of its own: the full `implement` record you write later repeats `redAtTheHead`, and `handoff_complete` reports the newest version.
A re-run pressed before Dispatch recorded the first version loses the failure.

The run that holds the failed job must have completed first.
A lane can fail while other lanes of its run still run, and until the run ends GitHub refuses both the log read and the re-run.
So read `gh run view <run-id> --json status --jq .status` first, and read the log and press the re-run only on `completed`.
A re-run GitHub refuses all the same starts no attempt and spends nothing: record GitHub's answer, and read the spend again on the next wake before you press.

## One re-run belongs to the head

The counted set is what GitHub counts for the pull request at its head: `gh pr checks <n>`.
Never add `--required`, which leaves out the lanes under an aggregate and the checks the base does not require.

The spend is read on the head's own `pull_request` runs, since the rollup keeps only the newest run of each check:

```bash
gh api "repos/<o>/<r>/actions/runs?head_sha=<head>&event=pull_request&per_page=100" \
  --jq '.workflow_runs[] | [.id,.name,.run_attempt,.conclusion] | @tsv'
```

Read it once the run has completed, before any re-run, over every run it lists: another run's second attempt spends the head's re-run too.
A run whose `run_attempt` is above 1 holds a re-run already pressed.
Read each of its earlier attempts, `<a>` from 1 to one below its `run_attempt`:

```bash
gh api --paginate "repos/<o>/<r>/actions/runs/<run-id>/attempts/<a>/jobs?per_page=100" \
  --jq '.total_count, (.jobs[] | [.name,.conclusion] | @tsv)'
```

Count the jobs against `total_count`: a short count is a read to make again, never a decision.
The re-run after an attempt spent nothing only when each job of that attempt that did not succeed or skip is `cancelled`, or is an aggregate that failed over such a lane.
Any other conclusion spent it.
A lane cancelled at two attempts of one run is read as `failure`.

The one re-run is `gh run rerun <run-id> --failed` in the head's own `pull_request` run.
When it is spent, re-run nothing: record the red, tell the architect, and end your fix or your step, naming the check and saying that the head's one re-run is spent.

## The act and the wait

Act on a red in the head's own `pull_request` run once that run has completed, however you learned of it.
A run that is not a `pull_request` run of the head, such as a by-hand `workflow_dispatch` run, counts for no pull request: press nothing there.
While the run is queued or in progress, or once while no `pull_request` run of the head holds the check, press nothing and end nothing on it: wait as below.
If after that wait no such run holds the check and the counted set settled without it, record the red and what the counted set holds, re-run nothing, and tell the architect.

In the turn that presses the re-run:

1. Subscribe to the pull request's topic, `github.<owner>.<repo>.pr.<n>.>`, as `skill://envoy` says under *Wait for CI or a merge*.

2. Go on only with work that reads none of the head's checks or runs.

3. End the turn with a last line that starts `WAITING` and names the re-run.

The wait is the end of the turn, never time inside it: no read of the head's checks or runs in that turn, no `gh run watch` and no `gh pr checks --watch`.
The next wake about the head allows one read: the settlement on that topic, the daemon's report of it or its prompt to read Dispatch again, your task sent again, or the phase reminder.
Read `gh run view <run-id> --json status,conclusion`; on a task that takes a fix, Dispatch's state of the check (`dispatch results --issue <issue>`) decides.
Any other wake, such as a subagent's result, is no leave to read: finish that work and end the turn `WAITING` again.

- Still queued or in progress: end the turn `WAITING` again.

- Green: record that you re-ran, with the run and the attempt, and go on as *What each red gets* says.

- Red again: record the red, tell the architect, and end your fix or your step, naming the check and saying that the head's one re-run is spent.
