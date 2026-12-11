# Red at the head

Read this before any role classifies or reruns a failed head check.
Retro reruns no CI job.
A red outside the change needs a record, not a commit forcing another task round.

## Decide whose failure it is

1. Read the completed run's failed log first.
   Read no failed log and request no rerun while the workflow still runs.
2. Resolve an aggregate failure to its failed prerequisite jobs. Classify each underlying failure.
3. Apply the first matching case:

| Failure | Owner |
| --- | --- |
| A PR-metadata check names this PR's title, body, labels, branch or commits | The change. Fix that field or code. |
| That check names a comment or review | Tell the architect. Rerun nothing. |
| A test fails in a changed Go package or Bun/Playwright test directory | The change. A local pod pass does not change that ownership. |
| Lint, type, build or format fails in the changed code | The change. |
| A non-test step reads a changed workflow, manifest, lock file or Dockerfile | The change. |
| Fetch 5xx, DNS, refusing registry/cache/index, ended runner, GitHub cancellation or timeout | Outside the change. |
| A fetch, limit or runner error in a metadata job | Use the non-test rule, not the metadata-field rule. |

Fix a change-caused failure in its assigned implementation, never by rerunning for a pass.
Another role tells the actual implementation agent. Assign no duplicate repair beside a running fix.
For an outside failure, make no commit. Record it before the allowed rerun.
One head gets at most one spent outside-failure rerun across all roles and runs.
A fix assignment changes the owner, not this allowance.
Fix mode remains off until separately enabled.

## Record before rerunning

Every rerunning role first comments on the pull request with the failed job's link and first failure line.
Fix mode remains off until separately enabled.
Only an assigned implementation or fix also writes an `implement` handoff version before `gh run rerun`.
That preservation version includes `redAtTheHead`, with each failure's:
- repository and pull-request number
- head SHA and check name
- run id, attempt and failed job
- failing test or step and first failure line

Read the first failure with `gh run view <run-id> --log-failed` once the run completes.
If the log read fails, record that error. It does not itself prevent the allowed rerun.
If no line identifies the failure, state that fact, the step and what the log contained.
This pre-rerun version preserves the failure that a later attempt can replace.
The implementation agent repeats `redAtTheHead` in its final full handoff and completes with that newest version.
Never submit the partial preservation record as completed implementation.
Other roles record in their own reports, not an `implement` handoff.

## Read the shared allowance

1. Read the complete `gh pr checks` set, not only required checks.
2. Read all listed `pull_request` runs at this head and their attempt numbers.
   A second attempt in another run can spend this head's allowance.
3. For each `run_attempt` above 1, read every earlier attempt's jobs through every page.
   Match the returned count to `total_count`. Repeat an incomplete read rather than deciding from it.
4. A prior rerun spends nothing only if every non-successful, non-skipped job was cancelled.
   An aggregate failing solely for a cancelled prerequisite also spends nothing.
   Treat a prerequisite cancelled on two attempts of one run as a failure.
5. A refused rerun spends nothing. Record GitHub's refusal.
   On the next wake, read the allowance again before another attempt.

Use only `gh run rerun <run-id> --failed` on this head's own `pull_request` run.
Rerun no `workflow_dispatch` or unrelated run. It counts for no PR-head proof.
Once the allowance is spent, rerun nothing. Record the red and tell the architect.
End the assigned fix or step with the check and spent allowance, subject to its other required work.
Fix mode remains off until separately enabled.

## Wait for the allowed rerun

Subscribe to the pull request's event topic before waiting.
While the run is queued or running, press nothing and do not end a fix merely for that red.
On the first observation with no matching head run, wait for its settlement or the next relevant wake.
If the settled counted set still has none, record what it contains. Rerun nothing and tell the architect.

After requesting the rerun, do only work that reads none of the head's checks or runs.
End that turn with a `WAITING` line naming the run and head.
Do not read, watch or poll those checks again in that turn.
A relevant head wake permits one new read, including settlement, task redelivery or a phase reminder.
An unrelated wake permits no new check read.
If the run still runs, end `WAITING` again.

After green, record its run id and attempt. Continue your assigned step.
An assigned fix or implementation ends only when its other required work is complete.
After red again, record it and tell the architect. Do not spend another rerun.
On a fix-taking task, Dispatch's ordinary result read decides the check, not the notification itself.
Read `skill://legion-pr-state/references/fix-work.md` for fix ownership and end integration.
Fix mode remains off until separately enabled.
