# An issue's plan

Part of `skill://legion-architect`, sections 1 and 2.
Read it before you write or give an issue's plan.
Stopping a task, a later version of a plan Legion runs and the reasons it gets for where its task stands, and the `task-stopped`, `retro-held` and `plan-not-taken` notices:
`skill://legion-architect/references/plan-changes.md`.

## The task block

You choose which steps each issue of your tree runs.
An issue whose experiment's group is `default` or `owner-alone` is the exception ("What Legion refuses").
The plan is the issue's `plan.md` document (`dispatch artifact` on the issue).
In this release it holds one `plan_task` block, the issue's task:

```markdown
:::plan_task{#a steps="implementer reviewer"}
What the task must deliver. What the steps after the first need to know, since no planner step
writes it for them. For each step, a fresh agent or the agent of an earlier step, and why.
:::
```

- Give the block `serves` naming the spec's `requirement` blocks, as a planner's task does, so the issue's coverage counts it.
  A change of `serves` alone changes no task.

- Steps that share a key, `<role>:<key>`, are one agent in one session, and a step with no key has an agent of its own.
  A tester or reviewer step gets a key that no implementation step of its task holds: an agent passes no work it wrote.
  Your role prompt gives the rules of keys, of a role at two steps and of each agent's name.
  Under `runtime: kubernetes` the pod holds one slot per role of the deployment and one per agent name of the plan in force, over every task, stopped ones too, and each slot shares the pod's reservation (2 CPU and 8Gi at the defaults).

## The roles and their order

Name the steps in `steps` in the order they run.
A step names one of Legion's roles in the table below, a role this deployment defines, or a role your plan defines (`skill://legion-architect/references/plan-roles.md`): your `Legion addressing` line lists the first two ("The roles of this deployment"), each with the type of its step.
A `planner` step may stand anywhere.
The first `implementer` step stands before each `tester`, `reviewer` and `acceptance:owner` step, which read the pull request it opens: a plan with none before one of them is refused with a reason that ends `This release of Legion does not carry it out yet.`
A later one may follow them, as in `implementer:a reviewer implementer:a`.
A role this deployment or your plan defines runs where its step stands, at the phase `step`, and reports pass or fail.
It reads no pull request, so it may stand anywhere too.
A role of the type implementation is the one exception: it stands before every `implementer` step.
The table lists Legion's steps in the default steps' order:

| Step | Type | Phase | What leaving it out means |
| --- | --- | --- | --- |
| `planner` | planning | `planning` | No implementation plan and no plan review: the steps work from your task's text and the spec. |
| `implementer` | implementation | `implementing` | Required: it also works the retro, and a failed step that names no earlier one returns to the first step of the type implementation before it, the implementer or a role of this deployment of that type where one stands before the implementer. |
| `tester` | testing | `testing` | Only the implementer records results against the checks, and no other step runs them again, except where a parent's pull request merged before its last round: you, or a subagent you dispatch, then run and record them (`skill://legion-architect/references/acceptance.md`, *The last round*). |
| `reviewer` | review | `reviewing` | No reviewer's approval: on a base whose rules require an approving review, the merger waits and tells you. |
| `acceptance:owner` | review | `accepting` | Your step: without it the last step's pass starts the retro, or holds a parent before it while issues beneath it are in the workflow, and nothing waits for you to read the evidence. |

Without `acceptance:owner`, retro holds the checks (`skill://legion-retro`), and so does a reviewer step if the task has one.
A reviewer step approves only once a pass stands for every `before_merge` check at the head.
Retro's first step sends back a check with no pass at the head, with two exceptions.
Do not send back a `ci_check` whose run has not concluded or cannot be read, whose derived result is a fail, or whose name no run answers (`absent`).
Send a whole-suite `run` to the architect as a finding, not a move back, since the implementer runs no whole suite.
Send an `absent` name as a finding too, unless GitHub holds the job back until its label is on.
On a task with no reviewer step and no `acceptance:owner`, such a check holds the merge only where the base branch requires it.
A step of a role of this deployment runs and holds the checks only as its prompt file asks.

## What Legion refuses

`register_plan` answers `409 PLAN_REFUSED` with `reasons: [{task, reason}]`, a reason for each cause, its `task` empty for a cause of the whole plan.
Past the first reasons of one kind, it counts the rest of that kind in one more reason, of the whole plan.
Give each task block an id of lowercase letters, digits and hyphens, starting with a letter or a digit, at most 64 bytes: Legion refuses any other id, since Dispatch records no step of such a task.
The refusals of a role block your plan defines: `skill://legion-architect/references/plan-roles.md`.
A step that names a role neither the deployment nor the plan defines is refused (`step <n> of task <t> names the role <role>, which neither the deployment nor the plan defines.`), and no release takes it.
The steps of one key, `<role>:<key>`, are one agent.
So a key whose steps name roles of two models is refused (`… one agent runs on one model.`), and so is one whose steps name roles of two harnesses (`… one agent runs on one harness.`).
Fix each reason and give a new version; the next refusal names what is left.
A reason that ends `This release of Legion does not carry it out yet.` names a plan a later release takes: write it again within the rules above.

An issue whose experiment's group is `default` or `owner-alone` takes no plan: give it none.
An issue of `default` runs the project's default steps.
An issue of `owner-alone` runs one task, `default`, of one step, `implementer:owner`: you, its owner, do the whole issue yourself in that step, in your own session, and then you do its retro.
Legion starts no planner, implementer, tester or reviewer for it; its merger merges it, as for any issue.
Once the daemon records such an issue, `register_plan` and `stop_task` on it answer `409 PLAN_NOT_TAKEN`, which is no fault of the plan, and name the group.
The one exception is a version that changes only the text of its running task `default`, which Legion takes as for any issue.
`read_record` shows such an issue: one of its `assignments` has `plan` `default` or `owner-alone`.

## When to give it

- **A root:** before `register_gate`, since its first step can start as soon as the gate opens.

- **A child:** before `release_children` releases it.
  The daemon has not recorded the child yet, so Legion keeps the plan until the release;
  the answer is the plan's `version` and each task with its `steps`, and `running` for a task that runs.
  A project's experiment draws the child when the daemon records it.
  If the child's group is `default` or `owner-alone`, its first step passes your plan over (`plan-not-taken`).
  A child the daemon has not recorded is refused once its Dispatch status is none of `triage`, `backlog`, `icebox` and `todo` (`ISSUE_ALREADY_RELEASED`).
  The child's first step can start in the same admission pass as its release, so a plan given after it comes too late.

## A root with no code of its own

When every change lands through children, the root's implementer opens its pull request on an empty commit.
Plan no code for the root, and create no child only to give it a commit.

## Reading how plans went

`dispatch steps --issue <KEY>` lists each run of each step of an issue and how it ended.
`dispatch plans --project <KEY>` lists each finished issue of a project with its plan and how that plan went.
Read it before you plan an issue like one that finished.
