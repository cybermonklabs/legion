# Required checks and reviews

Read this before deciding why a required check or review holds a pull request.

1. **Read what the base requires from both sources.** Repositories can use either or both:
   - Rulesets: every page of `repos/<o>/<r>/rules/branches/<base>`, entries of type `required_status_checks`, `workflows` or `code_scanning`.
   - Branch protection: `repos/<o>/<r>/branches/<base>`, field `protection.required_status_checks.checks`.

   URL-encode each part of the base name between its slashes.
   If either read is refused, the required set is unknown. Tell the architect.
   A base is strict if a ruleset's `strict_required_status_checks_policy` is `true`.
   It is also strict when protection's `enforcement_level` is not `off` and its required-status-check endpoint reads `strict: true`.
   That endpoint is `repos/<o>/<r>/branches/<base>/protection/required_status_checks`.
   A refused strictness read holds no approval and starts no merge.
2. **Read every page of the head's check runs and commit statuses.**
   The newest run of a name decides. Read the list, not the combined `state`.
   A head with no status can read `pending`. A skipped check ran nothing.

   For `merge-window`, select the newest run in this order:
   1. Read every page of `repos/<o>/<r>/commits/<headRefOid>/check-runs?check_name=merge-window&filter=all&per_page=100`.
   2. Keep runs whose `.app.id` matches a required `merge-window` `integration_id` in the base's `required_status_checks` rules. Without a required App, keep all Apps.
   3. Select the greatest check-run id (`max_by(.id)`) across the retained runs from all pages. Read its `status`, `conclusion` and `.output.title`.

3. **An unconcluded run decides nothing.**
   This includes `queued`, `requested`, `waiting`, `pending` and `in_progress`.
   Legion wakes the role when CI settles.
   An environment-approval wait does not settle. Tell the architect.
   While any head check runs, push no base merge merely for a required check without a pass.
   Its push would cancel that running check.
4. **For a required check without a run, use the first matching row.**

| What you read | Why no run starts | Act |
| --- | --- | --- |
| `DIRTY` | No pull-request run on a conflicting head. | Confirm the conflict, then use the base-merge procedure, unless queued. |
| A fork run is `action_required` | A maintainer must approve it. | Tell the architect. |
| Only a status or another repository's workflow reports it | This repository cannot start it. | Tell the architect. |
| A required workflow's path filter skips every changed file | A push starts no run. | Tell the architect, with the filter. |
| A passed run shares the head with another PR's check suites | Those suites hold it. | Tell the architect. It names that PR to the actual implementation agent for one empty issue-branch commit. Keep the phase and deciding-step carries. |
| `BLOCKED`, no fork or `action_required`, and `on: pull_request` types absent or containing `reopened` | The event started no run. | Close and reopen at the same head once. First wait the repository's documented interval, or one minute. |
| Any other case | Unknown. | Tell the architect with each read. |

A queued head follows `skill://legion-pr-state/references/merge-queue.md`, not an automatic base merge.
Use `skill://legion-pr-state/references/step-protocol.md` for the implementation agent's actual claim token.
The same tree clears another PR's suite hold. It does not restart a completed phase.

5. **Read the required reviews.**
   `reviewDecision` reads `REVIEW_REQUIRED` or `CHANGES_REQUESTED` when a required review is missing.
   `require_last_push_approval` needs an approval after the last push.
   A code-owner rule requires that owner's review.
   A running-fix approval exception never bypasses these repository merge requirements.
   Fix mode remains off until separately enabled.
