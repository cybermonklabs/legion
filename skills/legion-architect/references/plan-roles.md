# The roles of a task's steps and their order

Read this when you choose the steps of a task of an issue's plan; `skill://legion-architect/references/plan.md` sends you here.

Name the steps in `steps` in the order they run.
A `planner` step may stand at any place, and `implementer` stands before each `tester`, `reviewer` and `acceptance:owner` step of its task, since each of them reads the pull request the implementer opens: a plan that names one of them before its task's `implementer` step is refused with a reason that ends `This release of Legion does not carry it out yet.`
A task that needs other tasks may have no `implementer` step where no step of it is of the type implementation: its `tester`, `reviewer` and `acceptance:owner` steps then read the pull request that Legion opens for that task, which holds the work of the tasks it needs.
A task that needs no task and has no `implementer` step is refused, since its steps have no work to read.
The table lists the steps in the order of the default steps:

| Step | Type | Phase | What leaving it out means |
| --- | --- | --- | --- |
| `planner` | planning | `planning` | No implementation plan and no plan review: the steps work from your task's text and the spec. |
| `implementer` | implementation | `implementing` | Required in a task that needs no task; it also works the retro of the task that merges, and a failed step returns to it unless the failed step names an earlier one; in a task without it, a failed step stops the task, and where the task that merges has no step of the type implementation, you do its retro: Legion sends you its task, and you complete it with `handoff_complete` and your rating of the plan. |
| `tester` | testing | `testing` | Only the implementer records results against the checks, and no other step runs them again, except where a parent's pull request merged before its last round: you, or a subagent you dispatch, then run and record them (`skill://legion-architect/references/acceptance.md`, *The last round*). |
| `reviewer` | review | `reviewing` | No review: on a base whose rules require an approving review, the merger waits and tells you. |
| `acceptance:owner` | review | `accepting` | Your step; without it the last step's pass starts the merger and the retro together in the task that no task needs, or holds a parent before its merge and its retro while issues beneath it are in the workflow and not in `verifying`, and ends any other task; nothing waits for you to read the evidence. |

Without `acceptance:owner`, a reviewer step holds the checks where the task has one: it approves only once a pass stands for every `before_merge` check at the head.
The retro holds nothing: it runs beside the merge and reports a check with no pass standing, and a requirement it finds unmet, as a defect (`skill://legion-retro`).
A run that started before this release keeps the retro before the merge, and that retro moves no work back either.
So on a task with no tester, reviewer or `acceptance:owner` step, a check with no pass standing holds the merge only where it is among the checks the base branch requires.
