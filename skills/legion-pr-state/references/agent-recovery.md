# Agent and pod recovery

Read this for `pod-wait-held`, a fix/CI hold, or a persistent owner-step failure.
Read the actual claim and task before acting. A role name alone can identify the wrong numbered agent.
Fix mode remains off until separately enabled.

## A role waiting for its pod

A `pod-wait-held` notice arrives once for that wait and hold.
The pod can predate a deployment role or lack a keyed/numbered slot such as `implementer-2`.
After review-role clone support is enabled, a non-committing deployment role can also need a newer pod capability.
Read the notice's reason, pending update round, suspension and workspace state.

1. If an operator suspension prevents replacement, ask the operator to resume or stop it.
2. If your own controller suspension prevents replacement, resume or stop it through your authorized operation.
3. If idle release is off and no role runs, ask the operator with the exact reason.
4. If unpushed work or an unread workspace prevents replacement, have its agent preserve the work.
   Use `resume_agent` where the authorized recovery requires a resumed agent.
5. When a role starts or runs a turn, the wait ends.

Never propose deleting the pod. Do not bypass the update round or act under another agent's identity.

## Fix and CI holds

Fix mode remains off until separately enabled.
For an actual `fix_running` or `ci_at_head` hold, read `skill://legion-pr-state/references/fix-work.md`.
Report the checks and heads in `heldBy`. They are not necessarily child issues.
A retry, escalation or `todo` cannot release those holds.
A fix-claim death holds nothing by itself. Use the recorded cause, not an ordinary phase-retry guess.

## An owner's repeated failure

General owner execution remains staged.
For an actual owner-step or owner-retro assignment, read `skill://legion-pr-state/references/owner-recovery.md`.
Repeated failures alone require no stop or park. A persistent cause needs the recorded decision that reference specifies.
A done issue's after-close owner retro is not stopped or parked for failure.
