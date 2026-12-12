# The steps of an acceptance

Read this when `skill://legion-architect/references/acceptance.md` sends you here; that file states the rule each section here carries out.

## A check that fails on the base

When the merger holds the merge for a required check that fails on the base too, the change does not fail it, so nothing goes back:

1. Find the issue that tracks the base's failure with `dispatch search`, or file one when none does.
2. Add it to this issue's `blocked_by` links with `dispatch issue blocker add --issue <this issue> --blocked-by <its key>`, as `skill://dispatch` says for every wait.
3. Once the base's fix lands, tell the merger on its role topic, so it merges the base forward and the check runs on the fixed base.
