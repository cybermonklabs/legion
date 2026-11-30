# An issue's plan

Part of `skill://legion-architect`, sections 1 and 2.
Read it before you write or give an issue's plan.
Stopping a task, a later version of a plan Legion runs and the reasons it gets for where its task stands, and the `task-stopped`, `retro-held` and `plan-not-taken` notices:
`skill://legion-architect/references/plan-changes.md`.

## The task block

You choose which steps each issue of your tree runs, in any order and with no role required.
An issue of the group `default` or `owner-alone` is the exception ("What Legion refuses").
The plan is the issue's `plan.md` document (`dispatch artifact` on the issue).
In this release it holds one `plan_task` block, the issue's task:

```markdown
:::plan_task{#a steps="implementer reviewer"}
What the task must deliver. What the steps after the first need to know, since no planner step
writes it for them. For each step, a fresh agent or the agent of an earlier step, and why.
:::
```

- Give the block `serves` naming the spec's `requirement` blocks, so the issue's coverage counts it.
  A change of `serves` alone changes no task.

- Steps that share a key, `<role>:<key>`, are one agent in one session, and a step with no key has an agent of its own.
  A tester or reviewer step gets a key that no implementation step of its task holds: an agent passes no work it wrote.
  Your role prompt gives the rules of keys, of a role at two steps and of each agent's name.
  The key `owner`, on any role, makes a step yours to do on your own model, so its role must name no `model` (`skill://legion-architect/references/own-steps.md`).
  Under `runtime: kubernetes` the pod holds one slot per role of the deployment and one per agent name of the plan in force, over every task, stopped ones too, and each slot shares the pod's reservation (2 CPU and 8Gi at the defaults).

## The roles

Name the steps in `steps` in the order they run.
A step names one of Legion's roles in the table below, a role this deployment defines, or a role your plan defines (`skill://legion-architect/references/plan-roles.md`): your `Legion addressing` line lists the first two ("The roles of this deployment"), each with the type of its step.
A role this deployment or your plan defines runs where its step stands, at the phase `step`, and reports pass or fail.
The table lists Legion's steps in the default steps' order:

| Step | Type | Phase | What leaving it out means |
| --- | --- | --- | --- |
| `planner` | planning | `planning` | No plan or plan review: the steps work from your task's text and the spec. |
| `implementer` | implementation | `implementing` | None of this type: no new pull request, you do the retro, and a failed step naming none stops the task; otherwise the last such step's agent does the retro, and a failed step that names no earlier one returns to the first step of the type implementation before it, the implementer or a role of this deployment of that type. |
| `tester` | testing | `testing` | Only the step that wrote the change records results against the checks, and no other step runs them again, except where a parent's pull request merged before its last round: you, or a subagent you dispatch, then run and record them (`skill://legion-architect/references/acceptance.md`, *The last round*). |
| `reviewer` | review | `reviewing` | No reviewer's approval: where the base requires one, the merger waits and tells you; with no pull request, a reviewer ends its step by its verdict. |
| `acceptance:owner` | review | `accepting` | Your step: without it the last step's pass starts the retro, or holds a parent before it while issues beneath it are in the workflow. |
| `acceptance` | review | `accepting` | No fresh reading of the whole work; with it, a fresh agent reads the evidence and ends the step by its verdict. |

Without an acceptance step, retro holds the checks (`skill://legion-retro`), and so does a reviewer step if the task has one.
A reviewer step approves, or passes by its verdict, only once a pass stands for every `before_merge` check at the head.
Retro's first step sends back a check with no pass at the head, with two exceptions.
Do not send back a `ci_check` whose run has not concluded or cannot be read, whose derived result is a fail, or whose name no run answers (`absent`).
Send a whole-suite `run` to the architect as a finding, not a move back, since the implementer runs no whole suite.
Send an `absent` name as a finding too, unless GitHub holds the job back until its label is on.
A `ci_check` reads `no_head` on an issue with no pull request, so it can never pass there: rewrite such a check.
On a task with no reviewer or acceptance step, such a check holds the merge only where the base branch requires it.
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
A reason ending `This release of Legion does not carry it out yet.` names what a later release takes: more than one task, or a task block's `needs`, `owner` or `parent`.
Write the plan again as one task without them; a step's key `owner` is no such attribute.

An issue `read_record` shows in the group `default` or `owner-alone`, an `assignments` entry of that `plan`, takes no plan: give it none.
Once the daemon records it, `register_plan` and `stop_task` answer `409 PLAN_NOT_TAKEN`, no fault of the plan, but to a version that changes only the text of its running task `default`, which Legion takes.
Its one task `default` runs the default steps, or for `owner-alone` the one step `implementer:owner`: its own architect does the whole issue in its own session, then its retro.

## When to give it

- **A root:** before `register_gate`, since its first step can start as soon as the gate opens.

- **A child:** before `release_children` releases it, since its first step can start in the same admission pass.
  The daemon has not recorded the child yet, so Legion keeps the plan until the release;
  the answer is the plan's `version` and each task with its `steps`, and `running` for a task that runs.
  A project's experiment draws the child when the daemon records it, and where its group is `default` or `owner-alone` its first step passes your plan over (`plan-not-taken`).
  A child the daemon has not recorded is refused once its Dispatch status is none of `triage`, `backlog`, `icebox` and `todo` (`ISSUE_ALREADY_RELEASED`).

## A root with no code of its own

When every change lands through children, the agent of the root's implementation step, where it has one, opens its pull request on an empty commit.
Plan no code for the root, and create no child only to give it a commit.

## Reading how plans went

`dispatch steps --issue <KEY>` lists each run of each step of an issue and how it ended.
`dispatch plans --project <KEY>` lists each finished issue of a project with its plan and how that plan went.
Read it before you plan an issue like one that finished.
