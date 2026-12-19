# A required check with no run

Read it when the base requires a check that has no run on the head, at `skill://legion-pr-state` part 2.
Take the first row that fits.

| What you read | Why no run starts | Do |
| --- | --- | --- |
| `DIRTY` | No pull-request run on a conflicting head. | Confirm the conflict, then merge the base. |
| Runs of a fork's head stand `action_required` | A maintainer must approve them. | Tell the architect. |
| Only a commit status, or a workflow of another repository, reports the check | Nothing in this repository starts it. | Tell the architect. |
| A required workflow whose path filter skips each changed file | No push starts it. | Tell the architect, with the filter. |
| A passed run while another pull request's check suites are on the head commit | Those suites hold the check. | Tell the architect: a new commit of the same tree clears it. |
| `BLOCKED`, with no fork and nothing `action_required`. Its workflow is `on: pull_request`, with `types` holding `labeled` and `unlabeled` | The pull-request event started no run. | Add a label that means nothing, such as `ci-refresh`, then remove it (`gh pr edit --add-label ci-refresh`, then `gh pr edit --remove-label ci-refresh`), once for each head: each change starts a run at the same head. First wait as long as the repository's docs say, or one minute. Do not mark it a draft: Legion's mergers read that state. Never close it: Legion reads a close as closed unmerged. |
| Anything else | | Tell the architect, with each read. |
