# The steps of an acceptance

Read this when `skill://legion-architect/references/acceptance.md` sends you here; that file states the rule each section here carries out.

## A check that fails on the base

When the merger holds the merge for a required check that fails on the base too, the change does not fail it, so nothing goes back:

1. Find the issue that tracks the base's failure with `dispatch search`.
   Where none tracks it, have this issue's own team fix it in a separate pull request from the default branch.
   File a new issue for it only in the one case of the architect prompt's rule for found work, a change in another repository that the tree's token reaches, and none here: this issue is in `merging`, and an issue in `retro` or `merging` takes no new child, since the daemon refuses the child's release (`CHILD_UNDER_ACCEPTED_PARENT`).
   So this issue's own team makes such a change as a separate pull request from that repository's default branch.
   A change in a repository the token does not reach goes to a controller, as step 2 of `skill://legion-worker/references/findings.md` says.
2. Only where an issue tracks the failure, add it to this issue's `blocked_by` links, as `skill://dispatch` says for every wait; `dispatch issue-update --blocked-by` replaces the whole list, so read the list first.
   Where this team's own pull request carries the fix, add no link: this issue waits for that pull request's merge.
3. Once the base's fix lands, tell the merger on its role topic, so it merges the base forward and the check runs on the fixed base.
