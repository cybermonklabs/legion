# An issue's plan

Part of `skill://legion-architect`, sections 1 and 2.
Read it before you write or give an issue's plan.
Stopping a task, a later version of a plan Legion runs, and the `task-stopped`, `retro-held` and `plan-not-taken` notices:
`skill://legion-architect/references/plan-changes.md`.

## The task block

You choose which of Legion's steps each issue of your tree runs.
An issue whose experiment's group runs the project's default steps is the exception ("What Legion refuses", below).
The plan is the issue's `plan.md` document (`dispatch artifact` on the issue).
In this release it holds one `plan_task` block, the issue's one task:

```markdown
:::plan_task{#a steps="implementer reviewer" size="2h"}
What the task must deliver. What the steps after the first need to know, since no planner step
writes it for them. For every step, `acceptance:owner` included where the task has it, the agent
the work needs (for the owner's own `acceptance:owner` step, the owner; for each other step, a
fresh agent, or the agent of a named earlier step of this or an earlier issue)
and why: what it knows or must not know (the model or model family it runs on is no reason, and
neither is what the step does or checks; your own `acceptance:owner` step is yours, not a fresh
agent's or an earlier step's agent's).
Where this release cannot start that agent, or its session has ended: that choice, and then what
Legion does in its place.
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

- This release gives each role one agent for each issue, the session that role keeps after the issue leaves the workflow too.
  It cannot carry out your choice of a fresh or an earlier agent yet; write the choice all the same, because retro rates the plan's steps and the agent that worked each against it.

## The roles and their order

Read `skill://legion-architect/references/plan-steps.md#the-roles-and-their-order` for the steps, their order and what leaving each out means.

## What Legion refuses

Read `skill://legion-architect/references/plan-steps.md#what-legion-refuses` for `register_plan`'s refusals and the issues that take no plan.

## When to give it

- **A root:** before `register_gate`, because the gate's opening starts the root's first step.

- **A child:** before `release_children` releases it.
  The daemon has not recorded the child yet, so Legion keeps the plan until the release;
  the answer, as for any plan it takes, is the plan's `version` and each task with its `steps`, and `running` for a task that runs.
  A project's experiment draws the child when the daemon records it.
  If the child's group runs the project's default steps, its first step passes your plan over (`plan-not-taken`).
  A child the daemon has not recorded is refused once its Dispatch status is none of `triage`, `backlog`, `icebox` and `todo` (`ISSUE_ALREADY_RELEASED`).
  The child's first step can start in the same admission pass as its release, so a plan given after it comes too late.

After a stop of the task `default`, a `plan.md` that a planner of the default steps wrote holds that planner's task blocks.
The version you give replaces them with your own one block: delete theirs, and put what the next steps still need from the planner's plan into your task's text.

## Reading how plans went

`dispatch steps --issue <KEY>` lists each run of each step of an issue and how it ended.
`dispatch plans --project <KEY>` lists the 20 newest finished issues of a project that have a plan or a rating, each with its plan's source and steps, its retro's ratings, its time and its count of failed steps, under a header that counts them and every finished issue.
`dispatch plans --project <KEY> --since <time>` lists every finished issue of that window, those with no plan too.
Read how the plans of finished issues went before you choose the steps of an issue like one that finished.
