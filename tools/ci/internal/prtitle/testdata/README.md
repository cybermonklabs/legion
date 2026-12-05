# GitHub's answers, captured for the repair helper's tests

These files hold answers of GitHub's REST and GraphQL APIs about `cybermonklabs/legion`, as GitHub gave them.
The fake GitHub of `../fake_test.go` serves them, each as a test changes it, to the same selector and client code the helper runs.

The implementer of INFRA-7988 captured them on 2026-12-05, between 22:32Z and 22:45Z, through `gh` under a GitHub App installation token, at the REST API version `2022-11-28`.
No request wrote anything, no request carried a credential in its text, and no answer holds one.

## What was changed, and why

The repository is public, so the text people wrote is taken out and nothing else:

- a pull request's `title` and `body` are `(the title is removed from the capture)` and `(the body is removed from the capture)`;
- a run's `display_title` that is a pull request's title (every one that does not start with `PR #`) is `(the pull request title is removed from the capture)`;
- a run's `head_commit.message` is `(the commit message is removed from the capture)`, and its author and committer are `example-author <author@example.com>`;
- the login of the owner of the fork behind pull request 2653 is `example-fork-owner` wherever it stands, its URLs and its branch label among them.

Every id, SHA, time, status, conclusion and other field is as GitHub sent it.
A `.json` file is the body, compacted with `jq -c`.
An `.include.txt` file is what `gh api --include` printed: the status line, the headers byte for byte (CRLF line ends), a blank line and the body; `pull-4843.include.txt` and `runs-6a2a9a90-page-1.include.txt` have their bodies compacted with the changes above, and `edits-7358.include.txt` and `run-1-missing.include.txt` are byte for byte.

## The heads

- Pull request 4843 into `main`, head `4ff49f2cd863dae535f7865f8f51003771da2c2b`: three failed `pr-title.yaml` runs, the newest 44975262467 queued at 02:15:47Z on 2026-11-22 with its job started at 02:16:38Z, and a body edit at 2026-11-25T22:10:33Z.
- Pull request 7358 into `scratch/infra-7988/r1-main`, head `6a2a9a902f2f3b70b7d325437a62597bca3143ec`: a failed title run 47575678390 queued at 22:13:46Z with its job started at 22:25:13Z, two skipped base runs after it, a title rename at 22:26:47Z and the title run 47576939615 it queued at 22:26:49Z.
- Pull request 7313 into `main`, head `697d0824a55f9fd05fd3d13c6a2f40e3389454bf`: a successful newest run 47566103275, and three cancelled runs before it that never started their job and so made no `pr-title` check run.
- Pull request 2653 into `main` from a fork, head `7837abb79bf34b4bad9ef886b8fe742e32dbc562`: two failed runs with no job and no check run, and runs whose `pull_requests` is empty.

No captured cancelled `pr-title.yaml` run made a `pr-title` check run: of 40 cancelled runs read across the newest 1,000, none had a job, since a run that a concurrency group drops never starts one.
So `TestCutoverCancelledWithoutNewEdit` and the cancellation row of `TestRepairSelection` set the conclusion of run 44975262467 and of its check run 137063611577 to `cancelled`.
The other changes a test makes are named where it makes them: a run or check run set running or completed, a pull request closed or moved to another head, an edit history pointed at another time, a run dropped from its head's list.
No re-run was requested, so no answer of `POST .../rerun` is here: the fake answers 201 with `{}` for a completed run and 403 for one whose attempt has not completed, and the helper reads neither wording.

## The files and the commands that captured them

`R=repos/cybermonklabs/legion`.

- `pull-4843.include.txt`: `gh api --include $R/pulls/4843`
- `pull-7358.json`: `gh api $R/pulls/7358`
- `pull-7313.json`: `gh api $R/pulls/7313`
- `pulls-head-fork.json`: `gh api "$R/pulls?state=open&head=<fork owner>:dispatch/artifact-comments&per_page=100"`
- `runs-4ff49f2c.json`, `runs-6a2a9a90.json`, `runs-697d0824.json`, `runs-7837abb7.json`: `gh api "$R/actions/workflows/pr-title.yaml/runs?head_sha=<head>&per_page=100"`
- `runs-6a2a9a90-page-1.include.txt`: `gh api --include "$R/actions/workflows/pr-title.yaml/runs?head_sha=6a2a9a902f2f3b70b7d325437a62597bca3143ec&per_page=2"`, whose `Link` names the next page by the repository's id and whose `X-Ratelimit-*` headers are the REST budget's
- `run-44975262467.json` (failed), `run-47566083985.json` (cancelled), `run-47566103275.json` (successful), `run-41374017912.json` (a fork's, failed), `run-44975093685.json` (at attempt 2): `gh api $R/actions/runs/<id>`
- `run-44975093685-attempt-1.json`, `run-44975093685-attempt-2.json`: `gh api $R/actions/runs/44975093685/attempts/<n>`
- `run-1-missing.include.txt`: `gh api --include $R/actions/runs/1`, which answered 404 and exited 1
- `check-runs-4ff49f2c.json`, `check-runs-6a2a9a90.json`, `check-runs-697d0824.json`, `check-runs-7837abb7.json`: `gh api "$R/commits/<head>/check-runs?check_name=pr-title&filter=all&per_page=100"`
- `edits-4843.json`, `edits-7313.json`, and `edits-7358.include.txt` with `--include`, whose headers are the GraphQL budget's: `gh api graphql -f owner=cybermonklabs -f name=legion -F number=<n> -f query="$Q"`, where `$Q` is `editsQuery` of `../resources.go` word for word
- `open-prs-page-1.json`: `gh api graphql -f owner=cybermonklabs -f name=legion -f query="$P"`, where `$P` is `openQuery` of `../resources.go` with `first:3` for `first:100`
