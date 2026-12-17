# A required check with no run, or a failed `ci-ok` that tested nothing

Read it when the base requires a check that has no run on the head, or a required `ci-ok` failed, at `skill://legion-pr-state` part 2.
Take the first row that fits.

| What you read | Why no run starts | Do |
| --- | --- | --- |
| `DIRTY` | No pull-request run on a conflicting head. | Confirm the conflict, then merge the base. |
| Runs of a fork's head stand `action_required` | A maintainer must approve them. | Tell the architect. |
| Only a commit status, or a workflow of another repository, reports the check | Nothing in this repository starts it. | Tell the architect. |
| A required workflow whose path filter skips each changed file | No push starts it. | Tell the architect, with the filter. |
| A passed run while another pull request's check suites are on the head commit | Those suites hold the check. | Tell the architect: a new commit of the same tree clears it. |
| A job of the head's run is named for the check and says it did not test, such as `ci-ok (not tested: needs an approving review at this head)`, `ci-ok (not tested: a draft)` or `ci-ok (not tested: the merge window holds this pull request)` | The repository's CI tests a head only once an approving review stands and no hold does; an approval, or the hold's end, starts the run that tests the head and posts the check. | Decide your review on your own checks; after an approval, wait for the re-run's check. If the approval's `start-tests` job failed, re-run that one failed job. Never close and reopen or push for it. |
| A failed `ci-ok` whose message starts "Not tested: the merge window holds this pull request" (its failed job's log line, and its check run's annotation; the check run's own `.output.title` is empty), or one from a run of the head while the pull request was a draft | Such a run tested nothing: it failed only to keep an earlier pass, or a pass another run of that head could still post, out of the queue. | It is a hold, not a test failure: hold no review, pass or handoff on it, and a `ci_check` result derived from it counts as no result. The next run after the hold replaces it; an approval given under the hold starts that head's tests when the hold ends. Re-run nothing and push nothing for it. Any other failed `ci-ok` is red. |
| `BLOCKED`, with no fork and nothing `action_required`. Its workflow is `on: pull_request`, with `types` absent or holding `reopened` | The pull-request event started no run. | Close the pull request and reopen it at the same head, once for each head. First wait as long as the repository's docs say, or one minute. |
| Anything else | | Tell the architect, with each read. |
