# A required check with no run

Read it when the base requires a check that has no run on the head, at `skill://legion-pr-state` part 2.
Take the first row that fits.

| What you read | Why no run starts | Do |
| --- | --- | --- |
| `merge-bot`, with no run or with a failed run | Dispatch's merge bot, whose group the pull request waits for, posts `merge-bot` as a check run: a pass only in the moment before it merges the head, and a failure where it then did not merge. | Nothing: it is no red job, so ask no one. |
| `DIRTY` | No pull-request run on a conflicting head. | Confirm the conflict, then merge the base. |
| Runs of a fork's head stand `action_required` | A maintainer must approve them. | Tell the architect. |
| Only a commit status, or a workflow of another repository, reports the check | Nothing in this repository starts it. | Tell the architect. |
| A required workflow whose path filter skips each changed file | No push starts it. | Tell the architect, with the filter. |
| A passed run while another pull request's check suites are on the head commit | Those suites hold the check. | Tell the architect: a new commit of the same tree clears it. |
| `BLOCKED`, with no fork and nothing `action_required`. Its workflow is `on: pull_request`, with `types` absent or holding `reopened` | The pull-request event started no run. | Close the pull request and reopen it at the same head, once for each head. First wait as long as the repository's docs say, or one minute. |
| Anything else | | Tell the architect, with each read. |
