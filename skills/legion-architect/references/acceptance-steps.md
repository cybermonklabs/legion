# The steps of an acceptance

Read this when `skill://legion-architect/references/acceptance.md` sends you here; that file states the rule each section here carries out.

## A check that fails on the base

When the merger holds the merge for a required check that fails on the base too, the change does not fail it, so nothing goes back:

1. Search for the base's failure with `dispatch search` and follow `skill://legion-worker/references/findings.md` for tracked-issue coordination, overlap notices and recording the fix.
   File no issue and add no `blocked_by` link for this repair.

2. Outside that reference's active-holder exception, have your tree's implementer fix the base's failure in a separate pull request from the default branch, in any repository its credentials reach.

3. Once the base's fix merges, tell the merger on its role topic to merge the base forward, so the check runs on the fixed base.
