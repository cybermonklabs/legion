# The steps of an acceptance

Read this when `skill://legion-architect/references/acceptance.md` sends you here; that file states the rule each section here carries out.

## A check that fails on the base

When the merger holds the merge for a required check that fails on the base too, the change does not fail it, so nothing goes back:

1. Find the issue that tracks the base's failure with `dispatch search`, or file one when none does.
2. Read this issue's current `blocked_by` list: `dispatch issue-update --blocked-by` replaces the whole list.
   Add the issue fixing the base's required check to that list, as `skill://dispatch` says for code waits.
3. Once the base's fix lands, tell the merger on its role topic, so it merges the base forward and the check runs on the fixed base.
