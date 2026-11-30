---
name: legion-required-checks
description: "Use when you read which checks a pull request's base requires, when a required check has no run at the head, or when GitHub refuses a Legion merge for a required check. Also when the head reads `BLOCKED` and each run that you see is green."
---

# Required checks with no run

Find why a check that the base requires has no run at the head. Start the run where you can. Where you cannot, tell the architect.

**Done when:** one of these holds:

- Each required check has a run at the head.
- The head waits for a merge of the base.
- The architect has each case that you cannot settle, with your reads.

1. **REQUIRED: Read what the base requires.** A repository can use rulesets, branch protection or both. So read both:
   - The rulesets: `repos/<o>/<r>/rules/branches/<base>`. Take each entry of type `required_status_checks`, `workflows` or `code_scanning`.
   - The branch protection: `repos/<o>/<r>/branches/<base>`. Take `protection.required_status_checks.checks`.

   URL-encode each part of the base name between its slashes. A raw `#` or `%` in the path reads another branch. A `workflows` rule requires a workflow, maybe of another repository, that no status-check list names. A `code_scanning` rule requires an analysis that no status-check list names. Below, a required check is each item of these lists. When GitHub refuses either read, the required set is unknown. Tell the architect, with the refusal.
2. **REQUIRED: Read what the head has.** Read every page of the head's check runs and commit statuses with `gh api --paginate`. Set `per_page=100` on both reads. The newest run of a name decides. Read the list, not the combined `state`: it reads `pending` for a head with no status at all.
3. **REQUIRED: Wait for a run that has not concluded:** a check run that is `queued`, `requested`, `waiting`, `pending` or `in_progress`, or a commit status that is `pending`. The daemon tells you when CI settles on the head. A run that waits for the approval of an environment does not settle. Tell the architect.
4. **REQUIRED: For a required check with no run, take the first row that fits.**

| What you read | Why no run starts | Do |
| --- | --- | --- |
| `mergeStateStatus` reads `DIRTY` | GitHub starts no `pull_request` run on a head that conflicts with its base. | The merger merges the base forward (`skill://legion-merge-forward`). The reviewer merges nothing: the daemon has the implementer merge the base, and the reviewer reviews that merge in a later round. |
| `mergeStateStatus` reads `UNKNOWN` | GitHub did not compute it yet, or the read failed. | Tell the architect what you read. Check again on a wake. Do not poll. |
| On Legion, `dispatch-browser-pr / <job>` is absent and the run selects the full browser lane | The full lane runs the `@pr` cases under `dispatch-browser / <job>`. | If another check requires the full lane, have the architect use its check names for all browser checks. If `full-ci` alone selected it, keep the subset name for the next ordinary run. |
| A head from a fork whose workflow runs stand `action_required` in the list of Actions runs, not the check runs | A maintainer must approve the runs. | Tell the architect. |
| A check that only a commit status reports, or a workflow of another repository | Nothing in this repository starts it. | Tell the architect. |
| A required workflow whose path filter, as the merge commit of the pull request holds it, skips each changed file | No push to this head starts it. | Tell the architect, with the filter. The head or the workflow must change. |
| A required check whose run at the head passed, while the check suites of another pull request are on the same commit | Those suites hold the check, and a re-run does not clear them. | Tell the architect. A new commit of the same tree clears it. |
| A `BLOCKED` head, not from a fork, with no run `action_required`. The check comes from an `on: pull_request` workflow whose `types` are absent or include `reopened`, and whose `branches` filter keeps the base. | The pull-request event started no run. | Tell the architect why. Then close the pull request. After a minute, reopen it at the same head. Do this once for each head. The reopen starts each such check. |
| Anything else | | Tell the architect, with each read. |
