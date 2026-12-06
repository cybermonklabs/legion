# The steps of an acceptance

Read this when `skill://legion-architect/references/acceptance.md` sends you here.

## A check that fails on the base

When the merger holds the merge for a required check that fails on the base too, the change does not fail it, so nothing goes back:

1. Find the issue that tracks the base's failure with `dispatch search`, or file one when none does.
2. Add it to this issue's `blocked_by` links, as `skill://dispatch` says for every wait; `dispatch issue-update --blocked-by` replaces the whole list, so read the list first.
3. Once the base's fix lands, tell the merger on its role topic, so it merges the base forward and the check runs on the fixed base.

## Reading requirement coverage

1. Read `dispatch read --issue <KEY>`; read again on `Coverage: unavailable`.
2. List issues beneath it level by level with `dispatch issues --project <PROJECT> --parent <KEY> --all`, including roots of other trees.
3. Read `dispatch results --issue <KEY>` for this issue and each issue beneath it.
   A coverage count says a check serves the requirement, not that its latest result passed at the required head.

## A parent that merged first

Once its children close:

1. Run each check with no `ci_check` on the default branch and record each result, yourself or by a subagent you dispatch; `wait` for a subagent's report.
2. Read each `ci_check` result in `dispatch results`.
3. Post the results in the acceptance comment, then `sign_off`.

## After your sign-off

The task's steps after your acceptance run, then the merger merges the last step's head under the repository's rules, the retro beside it (before it on a run from before this release) moving no work back; you start none of it.
A person's request after your sign-off is a requirement of this issue: the role that holds the phase makes the `request_backward_move`.
When the merger reports:

- the issue moved back with `request_backward_move`: you start nothing;

- a merge GitHub refuses for a repository setting or an App permission:
  open a `dispatch ask` naming the pull request, the head and GitHub's refusal, and never bypass a rule;

- a required approving review that no reviewer step gave: open a `dispatch ask` naming the base rule.
  Do not wait for a reviewer phase the task does not have;

- a required check that fails on the base too:
  the change does not fail it, so send nothing back; the merger holds the merge with a `WAITING` line naming the check.
  The base's fix is yours to track and to tell the merger of, as "A check that fails on the base" in acceptance-steps.md says.

- a squash into a base other than the default branch:
  tell the implementer of each open pull request of the tree built on that branch whose issue is yours and still in `implementing` to merge that base forward.
  Past `implementing`, the daemon asks for that merge itself ("A conflicting head" in `skill://legion-architect/references/acceptance.md`).

