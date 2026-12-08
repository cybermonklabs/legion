# Plan steps and refusals

Part of `skill://legion-architect`, sections 1 and 2.
Read it before you write or give an issue's plan.

## The roles and their order

Name the steps in `steps` in the order they run.
A `planner` step may stand at any place, and `implementer` stands before each `tester`, `reviewer` and `acceptance:owner` step, since each of them reads the pull request the implementer opens: a plan that names one of them with no `implementer` step before it is refused with a reason that ends `This release of Legion does not carry it out yet.`
The table lists the steps in the order of the default steps:

| Step | Type | Phase | What leaving it out means |
| --- | --- | --- | --- |
| `planner` | planning | `planning` | No implementation plan and no plan review: the steps work from your task's text and the spec. |
| `implementer` | implementation | `implementing` | Required: it also works the retro, and a failed step returns to it unless the failed step names an earlier one. |
| `tester` | testing | `testing` | The `reviewer` step decides the checks, or, where the task has no `reviewer` step, the implementer's evidence serves: the deciding step runs, records and carries each result as `skill://legion-worker/references/results.md#what-a-result-is` says, except where a parent's pull request merged before its last round, when you, or a subagent you dispatch, run the checks and record each result (`skill://legion-architect/references/acceptance.md`, *The last round*). |
| `reviewer` | review | `reviewing` | No review: on a base whose rules require an approving review, the merger waits and tells you. |
| `acceptance:owner` | review | `accepting` | Your step: without it the last step's pass starts the merger and the retro together, or holds a parent before its merge and its retro while issues beneath it are in the workflow and not in `verifying`, and nothing waits for you to read the evidence. |

Without `acceptance:owner`, a reviewer step holds the checks where the task has one: it approves only once a pass stands for every `before_merge` check at the head.
The retro holds nothing: it runs beside the merge and reports a check with no pass standing, and a requirement it finds unmet, with `report_defect` (`skill://legion-retro`).
Where the pull request merged into another issue's branch, it sends them instead, like a retro after the close, to the tree's root architect, as its task says.
It leaves a failed `ci_check` to the merger and names one whose run has not concluded.
A run that started before this release keeps the retro before the merge, and that retro moves no work back either.
So on a task with no tester, reviewer or `acceptance:owner` step, a check with no pass standing holds the merge only where it is among the checks the base branch requires.

## What Legion refuses

`register_plan` answers `409 PLAN_REFUSED` with `reasons: [{task, reason}]`, a reason for each cause, its `task` empty for a cause of the whole plan.
Past the first reasons of one kind, it counts the rest of that kind in one more reason, of the whole plan.
Give each task block an id of lowercase letters, digits and hyphens, starting with a letter or a digit, at most 64 bytes: Legion refuses any other id, since Dispatch records no step of such a task.
Fix each reason and give a new version; the next refusal names what is left.
A reason that ends `This release of Legion does not carry it out yet.` names a plan a later release takes: write it again within the table above.

An issue whose experiment's group runs the project's default steps takes no plan: give it none, and it runs the default steps.
Once the daemon records such an issue, `register_plan` on it answers `409 PLAN_NOT_TAKEN`, which is no fault of the plan.
The one exception is a version that changes only the text of its running task `default`, which Legion takes as for any issue.
`read_record` shows such an issue: one of its `assignments` has `plan` `default`.

The reasons a version gets for where its task stands are in `skill://legion-architect/references/plan-changes.md`.

