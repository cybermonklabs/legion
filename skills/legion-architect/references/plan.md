# An issue's plan

Part of `skill://legion-architect`, sections 1 and 2.
Read it before you write or give an issue's plan.
Stopping a task, a later version of a plan Legion runs, and the `task-stopped`, `retro-held` and `plan-not-taken` notices:
`skill://legion-architect/references/plan-changes.md`.

## The task block

You choose which of Legion's steps each issue of your tree runs.
An issue whose experiment's group runs the project's default steps is the exception ("What Legion refuses", below).
The plan is the issue's `plan.md` document (`dispatch artifact` on the issue).
It holds one `plan_task` block for each task:

```markdown
:::plan_task{#a steps="implementer reviewer" size="2h"}
What the task must deliver. What the steps after the first need to know, since no planner step
writes it for them. For each step, a fresh agent or the agent of an earlier step, and why.
:::
```

- Give the block `serves` naming the spec's `requirement` blocks, as a planner's task does, so the issue's coverage counts it.
  A change of `serves` alone changes no task.

- Give the block `size`, the task's estimate: its expected working time, in minutes or hours (`45m`, `2h`, `1h30m`), never in days.
  A change of `size` alone changes no task.

- Before you list a task's repository guides, put a key after a step's role or choose a fresh or an earlier agent for a step, read `skill://legion-architect/references/plan-task-fields.md`.

## Several tasks

A task's `needs` names each task it needs, separated by spaces, each as a reference to that task's block: `dispatch://<KEY>/artifact/plan-md#b-<id>`.
Legion starts each task with no `needs` when the issue's work starts, so tasks that need nothing of each other run at one time.
It starts each other task once every task it needs is done, from their joined work, which its first step is told.
Exactly one task is needed by no task: Legion runs the retro and the merge in that task alone, and its pull request carries the work of every task to the default branch.
Each other task is done when its last step passes.

Each other task with a step of the type implementation and one need has its pull request against that need's branch, and one with several against its join branch, where Legion joins their work.
The implementer's completion of such a task is refused (`HANDOFF_PULL_REQUEST_BASE`) while its pull request is against another base, so never ask for another base in such a task's text.
A task with no step of the type implementation has the pull request Legion opens for it against the default branch.
Work that must build on unmerged work of the same issue is a task that `needs` the task that does it.

Task b, on the work of task a:

```markdown
:::plan_task{#b needs="dispatch://<KEY>/artifact/plan-md#b-a" steps="implementer reviewer" size="2h"}
What task b must deliver.
:::
```

## The roles and their order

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

## What Legion refuses

`register_plan` answers `409 PLAN_REFUSED` with `reasons: [{task, reason}]`, a reason for each cause, its `task` empty for a cause of the whole plan.
Past the first reasons of one kind, it counts the rest of that kind in one more reason, of the whole plan.
Give each task block an id of lowercase letters, digits and hyphens, starting with a letter or a digit, at most 64 bytes: Legion refuses any other id, since Dispatch records no step of such a task.
Fix each reason and give a new version; the next refusal names what is left.
A need that names no task of the plan, a need of a task of another issue (an issue waits for another issue by a `blocked_by` link between the two), a task that needs itself through other tasks, and more than one task that no task needs are each refused with a reason of its own.
A reason that ends `This release of Legion does not carry it out yet.` names a plan a later release takes: write it again within the table above.

An issue whose experiment's group runs the project's default steps takes no plan: give it none, and it runs the default steps.
Once the daemon records such an issue, `register_plan` on it answers `409 PLAN_NOT_TAKEN`, which is no fault of the plan.
The one exception is a version that changes only the text of its running task `default`, which Legion takes as for any issue.
`read_record` shows such an issue: one of its `assignments` has `plan` `default`.

The reasons a version gets for where its tasks stand are in `skill://legion-architect/references/plan-changes.md`.

## When to give it

- **A root:** before `register_gate`, because the gate's opening starts the root's first step.

- **A child:** before `release_children` releases it.
  The daemon has not recorded the child yet, so Legion keeps the plan until the release;
  the answer, as for any plan it takes, is the plan's `version`, each task with its `steps` and its `needs`, the tasks the version `added`, and `running` for a task that runs.
  A project's experiment draws the child when the daemon records it.
  If the child's group runs the project's default steps, its first step passes your plan over (`plan-not-taken`).
  A child the daemon has not recorded is refused once its Dispatch status is none of `triage`, `backlog`, `icebox` and `todo` (`ISSUE_ALREADY_RELEASED`).
  The child's first step can start in the same admission pass as its release, so a plan given after it comes too late.

After a stop of the task `default`, a `plan.md` that a planner of the default steps wrote holds that planner's task blocks.
The version you give replaces them with your own blocks: delete theirs, and put what the next steps still need from the planner's plan into your tasks' text.

## Reading how plans went

`dispatch steps --issue <KEY>` lists each run of each step of an issue and how it ended.
`dispatch plans --project <KEY>` lists each finished issue of a project with its plan and how that plan went.
Read it before you choose the steps of an issue like one that finished.
