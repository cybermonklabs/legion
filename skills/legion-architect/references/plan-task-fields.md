# A task's guides, keys, agents and needs

Read this when `skill://legion-architect/references/plan.md` sends you here; that file gives the task block these rules are for.

- List the repository guides the task's change matches by name in `skills` and the agent files of the directories it touches by path in `docs`, as `skill://legion-worker/references/repository-guides.md` says.
  Read the release's block schema with `curl -fsS "$DISPATCH_URL/api/v1/schema/blocks" | jq '.types[] | select(.name == "plan_task") | .attributes'`.
  Use attributes where the schema declares them for `plan_task`, or a `Skills:` line and a `Docs:` line in the task text where it does not.
  The implementer, tester and reviewer read what those fields name.

- A step may carry a key after its role, as in `steps="implementer:a tester reviewer"`: in this release it names the agent of its step, and this release refuses a key whose steps in one task are of two or more roles (`PLAN_REFUSED`, with a reason that ends `This release of Legion does not carry it out yet.`).
  A tester or reviewer step that reads the work of a task gets a key that no implementation step of its task holds: an agent passes no work it wrote.
  A key holds lowercase letters, digits and hyphens, starting with a letter, at most 32 bytes.
  Any key but `owner` may stand on any role but `acceptance`, and `owner` on `acceptance` alone.
  A key keeps the name it held in an earlier version, and any other agent takes the name of its first step's role, or that name with a number, as `implementer-2` (`skill://legion-architect/references/plan-changes.md` says when, and what that refuses).
  The steps of one key, `<role>:<key>`, are one agent.
  So a key whose steps name roles of two models is refused (`… one agent runs on one model.`), and so is one whose steps name roles of two harnesses (`… one agent runs on one harness.`).

- This release stores each step's key and the name of its agent.
  A plan of several tasks runs each step on the claim of the agent it names, and a plan of one task runs each step in the agent of its role, the session that role keeps after the issue leaves the workflow too.
  There it cannot carry out your choice of a fresh or an earlier agent yet; write the choice all the same, because retro rates the plan's steps and the agent that worked each against it.

## Several tasks

A task's `needs` names each task it needs, separated by spaces, each as a reference to that task's block: `dispatch://<KEY>/artifact/plan-md#b-<id>`.
Legion starts each task with no `needs` when the issue's work starts, so tasks that need nothing of each other run at one time.
It starts each other task once every task it needs is done, from their joined work, which its first step is told.
Exactly one task is needed by no task: Legion runs the retro and the merge in that task alone, and its pull request carries the work of every task to the default branch.
Each other task is done when its last step passes.

Each other task with one need has its pull request against that need's branch, and one with several against its join branch, where Legion joins their work.
The implementer's completion of such a task is refused (`HANDOFF_PULL_REQUEST_BASE`) while its pull request is against another base, so never ask for another base in such a task's text.
Work that must build on unmerged work of the same issue is a task that `needs` the task that does it.
A need that names no task of the plan, a need of a task of another issue (an issue waits for another issue by a `blocked_by` link between the two), a task that needs itself through other tasks, and more than one task that no task needs are each refused with a reason of its own.

Task b, on the work of task a:

```markdown
:::plan_task{#b needs="dispatch://<KEY>/artifact/plan-md#b-a" steps="implementer reviewer" size="2h"}
What task b must deliver.
:::
```
