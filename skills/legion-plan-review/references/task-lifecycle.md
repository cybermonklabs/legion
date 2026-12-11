# Task lifecycle

Read this before changing, stopping or restarting a task, or acting on its lifecycle notice.
Read `skill://legion-plan-review/references/plan-registration.md` for the current public refusals.
The parallel-task and many-merges procedures below apply only after their respective code is enabled.
This reference enables neither feature.

## Tasks and prerequisites

1. Write one executable `plan_task` block for each independently executed task.
2. Put space-separated block references in `needs` for work that the task uses.
   Example: `needs="dispatch://<KEY>/artifact/plan-md#b-a"`.
3. Keep each prerequisite's required attested head and integration evidence.
   A historical `done` label alone does not replace that proof.

An unresolved need, a need on an element or a dependency cycle is refused.
Current registration also refuses cross-issue needs. Use the supported issue-dependency route until that support changes.
Do not infer a global parent wait from a needed child. Only affected tasks must wait under the cross-issue design.
Current code can still hold an entire parent. Report that limitation rather than claiming selective execution is active.

After parallel-task enablement, independent tasks can run concurrently.
A dependent task starts from its prerequisites' joined work once their required evidence is ready.
One prerequisite supplies its branch. Several supply the joined branch.
Its first-step task identifies that work.
An implementation task that does not merge bases its pull request on that prerequisite or joined branch.
A dependent test/review task without implementation uses the default-branch-based pull request that its supported runtime opens.
Do not request a conflicting base in the task text.
Read `skill://legion-pr-state/references/working-copies.md` before using the assigned directory or branch.

## Children and release

Review a child's spec and register its plan before releasing it.
Tell its running architect the review's decision.
Across repositories, release after the needed merge, not after the source issue closes.
Release before accepting an ancestor.
If an accepted ancestor prevents release, use its authorized take-back procedure.
Fix and CI holds still restrict that move under `skill://legion-pr-state/references/fix-work.md`.
`ISSUE_NOT_OWNED` identifies a move owned by another architect, not loss of your issue's planning ownership.
A child proves a criterion it carries with its own check serving that criterion.
For a running-system criterion, name the surface and the repository skill that drives it.
This also applies without an implementation or tester step.

## Later versions and stops

A later version can add tasks and change or remove waiting or stopped tasks.
It cannot remove a task that another retained task still needs.
A text-only change to a running task leaves its current agent and step unchanged.
Later starts read the new text. Send a recorded current decision to the actual agent when it needs that decision now.
Stop a task before changing its running dependencies, execution shape or derived pull-request base.
A role definition change also changes every task naming that role.
A task whose deployment role disappears stops. Change the plan, or restore the role and use the permitted restart.

After parallel-task enablement, `stop_task` stops that task and makes its dependents wait.
Other tasks continue. The issue is held only when no task can run.
A stopped task retains an admission slot only where its stopped work normally retains one.
In accepting, retro or merging, that requires a live effective-review binding.
Do not promise that those phases always retain, or never retain, a slot.
The task-stopped reason identifies the waiting dependents and work that continues.
A worker-died notice with `held` identifies its task. Retry only that held task.
`retry_or_escalate` requires `task` when several tasks are held.
A stopped task instead needs an allowed later plan or the permitted root restart. Retry does not restart it.
`default` and enabled `owner-alone` experiment assignments retain their `PLAN_NOT_TAKEN` restrictions.

## Acceptance and records

Use `sign_off` with `task` to accept one of several accepting tasks.
`request_backward_move` uses the same selector.
`TASK_REQUIRED`, `TASK_NOT_AT_PHASE` and `SIGNOFF_OUTSIDE_ACCEPTING` change nothing.
A backward move names an earlier step. `return_to` disambiguates earlier `step` occurrences where the protocol requires it.
A failure without an explicit target returns to the first earlier implementation-type step.
With no such step, the supported no-implementation path stops for the owner's decision.

Counts belong to tasks. A backward move or tester failure is not a review round.
A non-owner review requesting changes, or a review-type failed step, counts a review round.
An owner review failure counts none.
`pr-blocked` reports the task at its cap without stopping or moving it.
Implementation, testing and review agents agree one complete list: file, line and condition that closes each finding.
The architect decides the revised plan. Tell the actual implementation agent, not an assumed first implementer.

Read reports from `dispatch steps` when the step writes no handoff.
A completed worker's death or a role-topic 404 does not erase its report.
Read `skill://legion-pr-state/references/step-protocol.md` for report versions and actual recipients.
A `phase-finished` before owner acceptance announces that task's acceptance, not an issue-wide pass.
A repeated `owner-step` belongs to the issue's own architect. Read the current task before acting.
A parent held before retro needs the named children completed or ended before that hold clears.
An accepted ancestor that must permit a child follows the existing authorized take-back procedure.
The retro itself returns no work. Ask the phase's authorized agent, or use the permitted later release.

## Several merges after the lift

Until the many-merges lift, Legion refuses plans with several merging tasks.
After the lift, put `merges="true"` on task B to merge B while independent tasks A and C continue.
A top-level task that no other task needs merges by default.
Two independent top-level tasks therefore produce two merges, one per task.
Tasks can finish without merging when another task includes their work.
Each merging task gets Legion's retro and merger. A non-merging task ends at its last step.
Do not put a merger or retro step in the plan.

The merger merges only the pull request named by its task, not another task's pull request.
A merge completes that task, not necessarily the issue.
The issue closes only after every task is done and the checks of its goal pass.
If B merged while D still implements, the issue is not done and still holds its admission slot.
Once D is done, goal checks can still hold the close, without retaining that slot.
A production look reporting `pending` keeps the issue pod while other issue work runs.
Its next look starts at the named time. It does not wait for the issue to leave the workflow.

Each merge closes the open pull requests whose work it includes.
The merge that ends the issue also closes the remaining open task pull requests.
A leave notice names each open pull request, except ones whose queued close already covers it.
On `pull-request-close-refused`, read each number and GitHub's refusal.
Those pull requests stay open. Legion will not repeat a permanent refusal.
Close one with `gh pr close`, using your own App, when its work should not merge.
Do not infer that close from the notice alone.

For an enabled no-pull-request task, read `skill://legion-pr-state/references/no-pull-request.md`.
For a fix or CI hold, read `skill://legion-pr-state/references/fix-work.md`.
Fix mode remains off until separately enabled.
