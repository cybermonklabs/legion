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

- List the repository guides the task's change matches by name in `skills` and the agent files of the directories it touches by path in `docs`, as `skill://legion-worker/references/repository-guides.md` says.
  Read the release's block schema with `curl -fsS "$DISPATCH_URL/api/v1/schema/blocks" | jq '.types[] | select(.name == "plan_task") | .attributes'`.
  Use attributes where the schema declares them for `plan_task`, or a `Skills:` line and a `Docs:` line in the task text where it does not.
  The implementer, tester and reviewer read what those fields name.

- A step may carry a key after its role, as in `steps="implementer:a tester reviewer"`: in this release it names the agent of its step, and this release refuses a key whose steps in one task are of two or more roles (`PLAN_REFUSED`, with a reason that ends `This release of Legion does not carry it out yet.`).
  A tester or reviewer step that reads the work of a task gets a key that no implementation step of its task holds: an agent passes no work it wrote.
  A key holds lowercase letters, digits and hyphens, starting with a letter, at most 32 bytes.
  Any key but `owner` may stand on any role but `acceptance`, and `owner` on `acceptance` alone.
  A key keeps the name it held in an earlier version, and any other agent takes the name of its first step's role, or that name with a number, as `implementer-2` (`skill://legion-architect/references/plan-changes.md` says when, and what that refuses).

- This release stores each step's key and the name of its agent.
  A plan of several tasks runs each step on the claim of the agent it names, and a plan of one task runs each step in the agent of its role, the session that role keeps after the issue leaves the workflow too.
  There it cannot carry out your choice of a fresh or an earlier agent yet; write the choice all the same, because retro rates the plan's steps and the agent that worked each against it.

## Several tasks

A task's `needs` names each task it needs, separated by spaces, each as a reference to that task's block: `dispatch://<KEY>/artifact/plan-md#b-<id>`.
Legion starts each task with no `needs` when the issue's work starts, so tasks that need nothing of each other run at one time.
It starts each other task once every task it needs is done, from their joined work, which its first step is told.
Exactly one task is needed by no task: Legion runs the retro and the merge in that task alone, and its pull request carries the work of every task to the default branch.
Each other task is done when its last step passes.

A task with one need has its pull request against that need's branch, and a task with several against its join branch, where Legion joins their work.
The implementer's completion of such a task is refused (`HANDOFF_PULL_REQUEST_BASE`) while its pull request is against another base, so never ask for another base in such a task's text.
Work that must build on unmerged work of the same issue is a task that `needs` the task that does it.

Task b, on the work of task a:

```markdown
:::plan_task{#b needs="dispatch://<KEY>/artifact/plan-md#b-a" steps="implementer reviewer" size="2h"}
What task b must deliver.
:::
```

## The roles and their order

Name the steps in `steps` in the order they run.
A `planner` step may stand at any place, and `implementer` stands before each `tester`, `reviewer` and `acceptance:owner` step, since each of them reads the pull request the implementer opens: a plan that names one of them with no `implementer` step before it is refused with a reason that ends `This release of Legion does not carry it out yet.`
The table lists the steps in the order of the default steps:

| Step | Type | Phase | What leaving it out means |
| --- | --- | --- | --- |
| `planner` | planning | `planning` | No implementation plan and no plan review: the steps work from your task's text and the spec. |
| `implementer` | implementation | `implementing` | Required. It also works the retro, and a failed step returns to it unless the failed step names an earlier one. |
| `tester` | testing | `testing` | Only the implementer records results against the checks, and no other step runs them again, except where a parent's pull request merged before its last round: you, or a subagent you dispatch, then run and record them (`skill://legion-architect/references/acceptance.md`, *The last round*). |
| `reviewer` | review | `reviewing` | No review: on a base whose rules require an approving review, the merger waits and tells you. |
| `acceptance:owner` | review | `accepting` | Your step. Without it the last step's pass starts the retro of the task that no task needs, or holds a parent before it while issues beneath it are in the workflow, and ends any other task; nothing waits for you to read the evidence. |

Without `acceptance:owner`, retro holds the checks (`skill://legion-retro`), and so does a reviewer step where the task has one.
A reviewer step approves only once a pass stands for every `before_merge` check at the head.
And retro's first step sends back a check with no pass standing there, except a `ci_check` whose run has not concluded or cannot be read.
So on a task with no reviewer step and no `acceptance:owner`, such a check holds the merge only where it is among the checks the base branch requires.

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
