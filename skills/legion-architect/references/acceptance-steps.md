# The steps of an acceptance

Read this when `skill://legion-architect/references/acceptance.md` sends you here; that file states the rule each section here carries out.

## A check that fails on the base

When the merger holds the merge for a required check that fails on the base too, the change does not fail it, so nothing goes back:

1. Find the issue that tracks the base's failure with `dispatch search`, or file one when none does.
2. Add it to this issue's `blocked_by` links, as `skill://dispatch` says for every wait; `dispatch issue-update --blocked-by` replaces the whole list, so read the list first.
3. Once the base's fix lands, tell the merger on its role topic, so it merges the base forward and the check runs on the fixed base.

## A parent merged before its last round

Once the children close:

1. Run each check with no `ci_check` on the default branch and record each result, yourself or by a subagent you dispatch; `wait` for a subagent's report.

2. Read each `ci_check` result in `dispatch results`.

3. Post the results in the acceptance comment, then `sign_off`.

## A review thread GitHub will not resolve

Only the pull request author's App resolves a thread, so the implementer resolves them all.
When GitHub refuses its `resolveReviewThread`, open a `dispatch ask` with the thread's URL and GitHub's message, for a person to resolve it, with the options resolved and could not.
