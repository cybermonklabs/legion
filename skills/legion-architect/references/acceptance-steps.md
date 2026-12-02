# The steps of an acceptance

Read this when `skill://legion-architect/references/acceptance.md` sends you here; that file states the rule each section here carries out.

## A check that fails on the base

When the merger holds the merge for a required check that fails on the base too, the change does not fail it, so nothing goes back:

1. Find the issue that tracks the failure with `dispatch search`. Fix the cause yourself unless its holder is `in_progress` and said on Envoy they are working on it now. Tell that holder what you need and by when, then take the fix if that time passes.
2. Continue independent work. Record an actual remaining dependency in `blocked_by` as `skill://dispatch` says. `dispatch issue-update --blocked-by` replaces the whole list, so read it first.
3. Once the fix merges, tell the merger on its role topic. It merges the base forward and the check runs on the fixed base.
